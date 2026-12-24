package store

import (
	"bytes"
	"context"
	"io"
	"sync"
	"testing"

	"guludrive/core"
)

func TestReadCacheServesRepeatsWithoutUpstream(t *testing.T) {
	s, b := newTestStore(t)
	s.cache.blockSize = 8 // small blocks so tiny test carriers span several blocks

	put(t, s, "/bucket/multi", "abcdefghijklmno") // 4 logical parts (4+4+4+3)
	ctx := context.Background()
	r1, _, err := s.Open(ctx, "/bucket/multi")
	if err != nil {
		t.Fatal(err)
	}
	full, err := io.ReadAll(r1)
	r1.Close()
	if err != nil || string(full) != "abcdefghijklmno" {
		t.Fatalf("cold read = %q, err=%v", full, err)
	}

	b.mu.Lock()
	opensAfterWarm := len(b.opens)
	b.mu.Unlock()
	if opensAfterWarm == 0 {
		t.Fatal("cold read unexpectedly avoided upstream")
	}

	r2, _, err := s.Open(ctx, "/bucket/multi")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = r2.Seek(5, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	rest, err := io.ReadAll(r2)
	if err != nil || string(rest) != "fghijklmno" {
		t.Fatalf("warm seek+read = %q, err=%v", rest, err)
	}
	if _, err = r2.Seek(2, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	small := make([]byte, 3)
	if _, err = io.ReadFull(r2, small); err != nil || string(small) != "cde" {
		t.Fatalf("partial warm read = %q, err=%v", small, err)
	}
	r2.Close()
	b.mu.Lock()
	opensAfterWarm2 := len(b.opens)
	b.mu.Unlock()
	if opensAfterWarm2 != opensAfterWarm {
		t.Fatalf("warm cached reads opened upstream %d extra times", opensAfterWarm2-opensAfterWarm)
	}

	// Persisted blocks survive a store reopen on the same DataDir.
	s = reopen(t, s)
	s.cache.blockSize = 8
	r3, _, err := s.Open(ctx, "/bucket/multi")
	if err != nil {
		t.Fatal(err)
	}
	afterReopen, err := io.ReadAll(r3)
	r3.Close()
	if err != nil || string(afterReopen) != "abcdefghijklmno" {
		t.Fatalf("post-reopen cached read = %q, err=%v", afterReopen, err)
	}
	b.mu.Lock()
	opensAfterReopen := len(b.opens)
	b.mu.Unlock()
	if opensAfterReopen != opensAfterWarm {
		t.Fatalf("persisted cache missed after reopen: %d extra upstream opens", opensAfterReopen-opensAfterWarm)
	}
}

type prefixTestBackend struct {
	*fakeBackend
}

type lazyPrefixBody struct {
	io.Reader
	prefix []byte
	sink   io.Writer
	once   sync.Once
}

func (r *lazyPrefixBody) Read(p []byte) (int, error) {
	r.once.Do(func() {
		if r.sink != nil && len(r.prefix) > 0 {
			_, _ = r.sink.Write(r.prefix)
		}
	})
	return r.Reader.Read(p)
}

func (r *lazyPrefixBody) Close() error { return nil }

func (b *prefixTestBackend) OpenRangePrefix(ctx context.Context, o core.RemoteObject, offset, length int64, sink io.Writer) (io.ReadCloser, error) {
	b.mu.Lock()
	data := b.data[o.ID]
	b.mu.Unlock()
	if offset < 0 || length < 0 || offset+length > int64(len(data)) {
		return nil, core.ErrInvalid
	}
	return &lazyPrefixBody{Reader: bytes.NewReader(data[offset : offset+length]), prefix: data[:offset], sink: sink}, nil
}

func TestOpenRangePrefixCachesSkippedPrefix(t *testing.T) {
	s, b := newTestStore(t)
	data := make([]byte, 4096)
	for i := range data {
		data[i] = byte((i*7 + 13) % 251)
	}
	o := core.RemoteObject{ID: "obj", AccountID: "acc", Size: int64(len(data))}
	b.mu.Lock()
	b.data[o.ID] = data
	b.mu.Unlock()

	s.cfg.Backend = &prefixTestBackend{fakeBackend: b}
	s.cache.blockSize = 128

	part := core.ObjectPart{
		Plan:    core.PartPlan{Offset: 0, Length: 2000},
		Carrier: core.Carrier{PayloadOffset: 100, PayloadSize: 2000, Size: 2112},
		Remote:  o,
	}
	const cStart = int64(1000)
	const length = int64(200)
	const cLimit = int64(2100)
	body, err := s.openPartStream(context.Background(), part, cStart, length, cLimit)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(body)
	body.Close()
	if err != nil || !bytes.Equal(got, data[cStart:cStart+length]) {
		t.Fatalf("streamed range mismatch: len=%d err=%v", len(got), err)
	}

	// Prefix blocks 0..6 ([0, 896)) were skipped by upstream and captured into cache.
	if n := s.cache.cachedPrefix(o, 0, 896, cLimit); n != 896 {
		t.Fatalf("cached prefix = %d, want 896", n)
	}
	buf := make([]byte, 896)
	if !s.cache.readRange(o, 0, buf, cLimit) || !bytes.Equal(buf, data[:896]) {
		t.Fatal("cached prefix bytes do not match original carrier prefix")
	}

	// Block 7 ([896, 1024)) straddles cStart=1000 and is only partially skipped:
	// it must never be reported as a complete cached block.
	if n := s.cache.cachedPrefix(o, 896, 1024, cLimit); n != 0 {
		t.Fatalf("partial boundary block was falsely cached: %d bytes", n)
	}

	// Stream collector skipped the unaligned 24 bytes [1000, 1024) and cached full block 8.
	if n := s.cache.cachedPrefix(o, 1024, 1152, cLimit); n != 128 {
		t.Fatalf("cached stream block = %d, want 128", n)
	}
	tail := make([]byte, 128)
	if !s.cache.readRange(o, 1024, tail, cLimit) || !bytes.Equal(tail, data[1024:1152]) {
		t.Fatal("cached stream block misaligned after skip")
	}
}
