package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"guludrive/core"
)

const (
	defaultCacheBlockSize = int64(2 << 20) // 2 MiB carrier-aligned blocks
	defaultCacheBudget    = int64(2 << 30) // 2 GiB total on-disk budget
)

// readCache stores complete, immutable carrier-aligned blocks in DataDir/cache.
// Only fully fetched blocks are persisted atomically (tmp + rename), so a
// partial stream or failed request never produces a truncated cache entry.
// Eviction is LRU by modification time and strictly budget bounded.
type readCache struct {
	dir       string
	blockSize int64
	budget    int64
	used      atomic.Int64
	evictMu   sync.Mutex
}

func newReadCache(dir string) *readCache {
	c := &readCache{dir: dir, blockSize: defaultCacheBlockSize, budget: defaultCacheBudget}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil
	}
	var used int64
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		name := d.Name()
		if strings.HasPrefix(name, "tmp-") {
			_ = os.Remove(p) // Startup cleanup: no writers exist yet.
			return nil
		}
		if strings.HasSuffix(name, ".bin") {
			if info, e := d.Info(); e == nil && info.Mode().IsRegular() {
				used += info.Size()
			}
		}
		return nil
	})
	c.used.Store(used)
	return c
}

func cacheObjectKey(o core.RemoteObject) string {
	sum := sha256.Sum256([]byte(o.AccountID + "\x00" + o.ID + "\x00" + strconv.FormatInt(o.Size, 10)))
	return hex.EncodeToString(sum[:16])
}

func (c *readCache) blockPath(key string, index int64) string {
	return filepath.Join(c.dir, key, strconv.FormatInt(index, 10)+".bin")
}

func (c *readCache) expectedBlockSize(index, carrierEnd int64) int64 {
	if index < 0 || carrierEnd <= 0 || index*c.blockSize >= carrierEnd {
		return 0
	}
	return min((index+1)*c.blockSize, carrierEnd) - index*c.blockSize
}

// blockComplete verifies the exact expected byte length without reading data.
func (c *readCache) blockComplete(path string, size int64) bool {
	if size <= 0 {
		return false
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() != size {
		return false
	}
	if time.Since(info.ModTime()) > 15*time.Minute {
		_ = os.Chtimes(path, time.Now(), time.Now())
	}
	return true
}

// cachedPrefix returns how many bytes starting at full-carrier offset from are
// contiguously backed by complete cache blocks, capped by to and carrierEnd.
func (c *readCache) cachedPrefix(o core.RemoteObject, from, to, carrierEnd int64) int64 {
	if from < 0 || from >= to || from >= carrierEnd {
		return 0
	}
	key := cacheObjectKey(o)
	limit := min(to, carrierEnd)
	cur := from
	for cur < limit {
		idx := cur / c.blockSize
		end := min((idx+1)*c.blockSize, carrierEnd, limit)
		if !c.blockComplete(c.blockPath(key, idx), c.expectedBlockSize(idx, carrierEnd)) {
			break
		}
		cur = end
	}
	return cur - from
}

// readRange fills p with cached carrier bytes [from, from+len(p)). If any block
// is missing, the return value is false and callers serve from upstream.
func (c *readCache) readRange(o core.RemoteObject, from int64, p []byte, carrierEnd int64) bool {
	key := cacheObjectKey(o)
	done := 0
	for done < len(p) {
		carrierPos := from + int64(done)
		idx := carrierPos / c.blockSize
		size := c.expectedBlockSize(idx, carrierEnd)
		f, err := os.Open(c.blockPath(key, idx))
		if err != nil {
			return false
		}
		st, err := f.Stat()
		if err != nil || st.Size() != size {
			_ = f.Close()
			return false
		}
		endInBlock := min(size-(carrierPos-idx*c.blockSize), int64(len(p)-done))
		_, err = f.ReadAt(p[done:done+int(endInBlock)], carrierPos-idx*c.blockSize)
		_ = f.Close()
		if err != nil {
			return false
		}
		done += int(endInBlock)
	}
	return true
}

func (c *readCache) writeBlock(dir string, index int64, data []byte) {
	if len(data) == 0 {
		return
	}
	final := filepath.Join(dir, strconv.FormatInt(index, 10)+".bin")
	if info, err := os.Stat(final); err == nil && info.Size() == int64(len(data)) {
		return // Already present with the exact expected size.
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return
	}
	f, err := os.CreateTemp(dir, "tmp-*")
	if err != nil {
		return
	}
	tmp := f.Name()
	_, werr := f.Write(data)
	cerr := f.Close()
	if werr == nil && cerr == nil {
		err = os.Rename(tmp, final)
	} else if werr != nil {
		err = werr
	} else {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(tmp)
		return
	}
	c.used.Add(int64(len(data)))
	if c.used.Load() > c.budget {
		c.evict()
	}
}

type cacheFile struct {
	path    string
	size    int64
	modTime time.Time
}

// evict enforces the byte budget using LRU (mtime) order. Concurrent callers
// coalesce via TryLock, and disk usage is re-measured under the lock so the
// counter never drifts from reality.
func (c *readCache) evict() {
	if c == nil || !c.evictMu.TryLock() {
		return
	}
	defer c.evictMu.Unlock()
	var files []cacheFile
	var total int64
	dirs := map[string]struct{}{}
	cutoff := time.Now().Add(-time.Hour)
	_ = filepath.WalkDir(c.dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || p == c.dir {
			return nil
		}
		if d.IsDir() {
			dirs[p] = struct{}{}
			return nil
		}
		name := d.Name()
		info, e := d.Info()
		if e != nil || !info.Mode().IsRegular() {
			return nil
		}
		if strings.HasPrefix(name, "tmp-") {
			if info.ModTime().Before(cutoff) {
				_ = os.Remove(p)
			}
			return nil
		}
		if strings.HasSuffix(name, ".bin") {
			files = append(files, cacheFile{p, info.Size(), info.ModTime()})
			total += info.Size()
		}
		return nil
	})
	if total > c.budget {
		sort.Slice(files, func(i, j int) bool { return files[i].modTime.Before(files[j].modTime) })
		target := c.budget * 9 / 10
		for _, f := range files {
			if total <= target {
				break
			}
			if err := os.Remove(f.path); err == nil {
				total -= f.size
			}
		}
	}
	for dir := range dirs {
		_ = os.Remove(dir) // Only removes directories that became empty.
	}
	c.used.Store(total)
}

// blockCollector buffers a sequential carrier byte stream and writes only
// complete, block-aligned blocks to the cache. Partial tail blocks are dropped.
type blockCollector struct {
	rc    *readCache
	dir   string
	index int64
	skip  int64
	pos   int64
	limit int64
	buf   []byte
	done  bool
}

func (c *readCache) newBlockCollector(o core.RemoteObject, start, limit int64) *blockCollector {
	if c == nil || start < 0 || limit <= start {
		return &blockCollector{done: true}
	}
	aligned := ((start + c.blockSize - 1) / c.blockSize) * c.blockSize
	collector := &blockCollector{rc: c, dir: filepath.Join(c.dir, cacheObjectKey(o)), index: aligned / c.blockSize, pos: aligned, limit: limit}
	if aligned > start {
		collector.skip = aligned - start
	}
	if collector.pos >= limit {
		collector.done = true
	}
	return collector
}

func (c *blockCollector) Write(p []byte) (int, error) {
	total := len(p)
	if c.done || len(p) == 0 {
		return total, nil
	}
	if c.skip > 0 {
		n := min(int64(len(p)), c.skip)
		c.skip -= n
		p = p[n:]
	}
	for len(p) > 0 && !c.done {
		target := min(c.rc.blockSize, c.limit-c.pos)
		need := target - int64(len(c.buf))
		take := min(int64(len(p)), need)
		c.buf = append(c.buf, p[:take]...)
		c.pos += take
		p = p[take:]
		if int64(len(c.buf)) == target {
			c.rc.writeBlock(c.dir, c.index, c.buf)
			c.buf = c.buf[:0]
			c.index++
			if c.pos >= c.limit {
				c.done = true
			}
		}
	}
	return total, nil
}

type cachingReadCloser struct {
	io.ReadCloser
	collector *blockCollector
}

func (r *cachingReadCloser) Read(p []byte) (int, error) {
	n, err := r.ReadCloser.Read(p)
	if n > 0 && r.collector != nil {
		_, _ = r.collector.Write(p[:n])
	}
	return n, err
}

type prefixRangeBackend interface {
	OpenRangePrefix(context.Context, core.RemoteObject, int64, int64, io.Writer) (io.ReadCloser, error)
}

// openPartStream opens logical part bytes starting at full-carrier coordinate
// cStart, teeing fetched payload bytes into the block cache and, when the
// backend supports it, caching the discarded prefix [0, cStart) too.
func (s *Store) openPartStream(ctx context.Context, part core.ObjectPart, cStart, length, cLimit int64) (io.ReadCloser, error) {
	if s.cache == nil {
		return s.cfg.Backend.OpenRange(ctx, part.Remote, cStart, length)
	}
	streamCollector := s.cache.newBlockCollector(part.Remote, cStart, cLimit)
	var body io.ReadCloser
	var err error
	if pb, ok := s.cfg.Backend.(prefixRangeBackend); ok {
		prefixLimit := (cStart / s.cache.blockSize) * s.cache.blockSize
		prefixCollector := s.cache.newBlockCollector(part.Remote, 0, prefixLimit)
		body, err = pb.OpenRangePrefix(ctx, part.Remote, cStart, length, prefixCollector)
	} else {
		body, err = s.cfg.Backend.OpenRange(ctx, part.Remote, cStart, length)
	}
	if err != nil {
		if body != nil {
			_ = body.Close()
		}
		return nil, err
	}
	if body == nil {
		return nil, core.ErrInvalid
	}
	return &cachingReadCloser{ReadCloser: body, collector: streamCollector}, nil
}
