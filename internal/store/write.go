package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"guludrive/core"
)

type writeSession struct {
	// mu serializes this receiver and its Commit/Abort, not the whole Store.
	mu        sync.Mutex
	s         *Store
	id, p     string
	bucketID  int64
	f         *os.File
	opts      core.WriteOptions
	count     int64
	done      bool
	result    core.Entry
	ctx       context.Context
	cancel    context.CancelFunc
	resumable bool
	durable   bool
}

func newID() (string, error) {
	var b [16]byte
	if _, e := rand.Read(b[:]); e != nil {
		return "", e
	}
	return hex.EncodeToString(b[:]), nil
}

func (s *Store) BeginWrite(ctx context.Context, p string, opts core.WriteOptions) (core.WriteSession, error) {
	return s.beginWrite(ctx, p, opts, false, false)
}

func (s *Store) BeginQueuedWrite(ctx context.Context, p string, opts core.WriteOptions) (core.QueuedWriteSession, error) {
	w, err := s.beginWrite(ctx, p, opts, false, true)
	if err != nil {
		return nil, err
	}
	return w.(core.QueuedWriteSession), nil
}

func (s *Store) beginWrite(ctx context.Context, p string, opts core.WriteOptions, resumable, durable bool) (core.WriteSession, error) {
	p, e := core.NormalizePath(p)
	if e != nil {
		return nil, e
	}
	if p == "/" || path.Dir(p) == "/" || opts.ExpectedLength < -1 || opts.ExpectedLength > s.cfg.MaxFileSize {
		return nil, core.ErrInvalid
	}
	sessionBase := ctx
	if resumable || durable {
		sessionBase = s.ctx
	}
	ctx, done, e := s.mutation(ctx)
	if e != nil {
		return nil, e
	}
	defer done()
	blocked, e := s.hasUnpublishedWrite(ctx, p)
	if e != nil {
		return nil, e
	}
	if blocked {
		return nil, core.ErrConflict
	}
	parent, e := lookup(ctx, s.db, path.Dir(p))
	if e != nil {
		return nil, e
	}
	if !parent.IsDir {
		return nil, core.ErrNotDir
	}
	existing, e := lookup(ctx, s.db, p)
	if e != nil && !errors.Is(e, core.ErrNotFound) {
		return nil, e
	}
	if e == nil && existing.IsDir {
		return nil, core.ErrIsDir
	}
	if opts.IfNoneMatch && e == nil {
		return nil, core.ErrPrecondition
	}
	if opts.ExpectedID != nil && (e != nil || existing.ID != *opts.ExpectedID) {
		return nil, core.ErrPrecondition
	}
	if opts.ExpectedVersion != nil && (e != nil || existing.Version != *opts.ExpectedVersion) {
		return nil, core.ErrPrecondition
	}
	if e != nil {
		existing = node{}
	}
	bucket, e := s.bucket(ctx, p)
	if e != nil {
		return nil, e
	}
	album := bucket.Album
	id, e := newID()
	if e != nil {
		return nil, e
	}
	spool := filepath.Join(s.cfg.DataDir, "temp", id+".raw")
	f, e := os.OpenFile(spool, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if e != nil {
		return nil, e
	}
	if resumable {
		e = f.Sync()
		if e == nil {
			e = syncDirectory(filepath.Dir(spool))
		}
		if e != nil {
			_ = f.Close()
			_ = os.Remove(spool)
			return nil, e
		}
	}
	now := time.Now()
	mt := now
	if opts.ModTime != nil {
		mt = *opts.ModTime
		v := *opts.ModTime
		opts.ModTime = &v
	}
	if opts.ExpectedID != nil {
		v := *opts.ExpectedID
		opts.ExpectedID = &v
	}
	if opts.ExpectedVersion != nil {
		v := *opts.ExpectedVersion
		opts.ExpectedVersion = &v
	}
	jobSQL := `INSERT INTO jobs(id,kind,path,state,created,updated,spool,album,account,expected_id,expected_version,content_type,mtime) VALUES(?,'write',?,'receiving',?,?,?,?,?,?,?,?,?)`
	if durable {
		jobSQL = `INSERT INTO jobs(id,kind,path,state,created,updated,spool,album,account,expected_id,expected_version,content_type,mtime,durable) VALUES(?,'write',?,'receiving',?,?,?,?,?,?,?,?,?,1)`
	}
	if resumable {
		tx, txErr := s.db.BeginTx(ctx, nil)
		if txErr != nil {
			e = txErr
		} else {
			_, e = tx.ExecContext(ctx, jobSQL, id, p, now.UnixNano(), now.UnixNano(), spool, album.ID, album.AccountID, existing.ID, existing.Version, opts.ContentType, mt.UnixNano())
			if e == nil {
				_, e = tx.ExecContext(ctx, "INSERT INTO upload_sessions(job,expected_length,bucket_id,expires) VALUES(?,?,?,?)", id, opts.ExpectedLength, bucket.ID, time.Now().Add(uploadSessionTTL).UnixNano())
			}
			if e == nil {
				e = tx.Commit()
			} else {
				_ = tx.Rollback()
			}
		}
	} else {
		_, e = s.db.ExecContext(ctx, jobSQL, id, p, now.UnixNano(), now.UnixNano(), spool, album.ID, album.AccountID, existing.ID, existing.Version, opts.ContentType, mt.UnixNano())
	}
	if e != nil {
		f.Close()
		os.Remove(spool)
		return nil, e
	}
	c, cancel := context.WithCancel(sessionBase)
	w := &writeSession{s: s, id: id, p: p, bucketID: bucket.ID, f: f, opts: opts, ctx: c, cancel: cancel, resumable: resumable, durable: durable}
	s.stateMu.Lock()
	if e = ctx.Err(); e != nil || s.closed {
		s.stateMu.Unlock()
		w.abortLocked() // Not exposed yet; still part of this admitted operation.
		if e == nil {
			e = core.ErrBusy
		}
		return nil, e
	}
	s.sessions[w] = struct{}{}
	s.stateMu.Unlock()
	if !resumable && !durable {
		context.AfterFunc(c, func() { _ = w.Abort() })
	}
	return w, nil
}

func (w *writeSession) Write(p []byte) (int, error) {
	ctx, done, e := w.s.start(w.ctx)
	if e != nil {
		return 0, e
	}
	defer done()
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.done {
		return 0, w.finishedError()
	}
	if e = ctx.Err(); e != nil {
		w.abortLocked()
		return 0, e
	}
	limit := w.s.cfg.MaxFileSize
	if w.opts.ExpectedLength >= 0 && w.opts.ExpectedLength < limit {
		limit = w.opts.ExpectedLength
	}
	if int64(len(p)) > limit-w.count {
		w.abortLocked()
		return 0, fmt.Errorf("%w: write length exceeded", core.ErrInvalid)
	}
	n, e := w.f.Write(p)
	w.count += int64(n)
	if e != nil {
		w.abortLocked()
	}
	return n, e
}

func (w *writeSession) finishedError() error {
	if w.result.ID == 0 && w.result.Path == "" && w.ctx.Err() != nil {
		return w.ctx.Err()
	}
	return core.ErrConflict
}

func (w *writeSession) detach() {
	w.s.stateMu.Lock()
	delete(w.s.sessions, w)
	w.s.stateMu.Unlock()
}

// abortLocked is only used while holding w.mu (or before exposing w).
func (w *writeSession) abortLocked() error {
	if w.done {
		return nil
	}
	w.done = true
	w.cancel()
	if w.f != nil {
		w.f.Close()
	}
	_, _ = w.s.db.ExecContext(context.Background(), "DELETE FROM upload_sessions WHERE job=?", w.id)
	w.s.setJob(context.Background(), w.id, "aborted", "write aborted")
	w.s.cleanupJob(w.id)
	w.detach()
	return nil
}

// Abort never publishes, and cancellation interrupts a concurrent commit.
func (w *writeSession) Abort() error {
	w.cancel()
	_, done, e := w.s.start(context.Background())
	if e != nil {
		// Once shutdown owns the sessions, it performs cleanup before closing DB.
		return nil
	}
	defer done()
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.abortLocked()
}

func (w *writeSession) Close() error { return w.Abort() }

func (w *writeSession) Commit(ctx context.Context) (core.Entry, error) {
	entry, _, err := w.commit(ctx, false)
	return entry, err
}

func (w *writeSession) CommitAsync(ctx context.Context) (core.Entry, string, error) {
	return w.commit(ctx, true)
}

func (w *writeSession) commit(ctx context.Context, asynchronous bool) (core.Entry, string, error) {
	s := w.s
	operationCtx := ctx
	if asynchronous {
		operationCtx = s.ctx
	}
	c, done, e := s.start(operationCtx)
	if e != nil {
		w.Abort()
		return core.Entry{}, "", e
	}
	defer done()
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.done {
		return core.Entry{}, "", w.finishedError()
	}

	c, cancel := context.WithCancel(c)
	if asynchronous {
		defer cancel()
	} else {
		stop := context.AfterFunc(w.ctx, cancel)
		defer func() { stop(); cancel(); w.cancel() }()
	}
	s.mutationMu.Lock()
	defer s.mutationMu.Unlock()
	if e = c.Err(); e == nil && !asynchronous {
		e = w.ctx.Err()
	}
	if e != nil {
		w.abortLocked()
		return core.Entry{}, "", e
	}
	bucket, err := s.bucket(c, w.p)
	if err != nil || bucket.ID != w.bucketID {
		w.abortLocked()
		return core.Entry{}, "", core.ErrConflict
	}
	if w.opts.ExpectedLength >= 0 && w.count != w.opts.ExpectedLength {
		w.abortLocked()
		return core.Entry{}, "", fmt.Errorf("%w: short input", core.ErrInvalid)
	}
	if e = w.f.Sync(); e == nil {
		e = w.f.Close()
	}
	if e == nil {
		e = syncDirectory(filepath.Dir(w.f.Name()))
	}
	if e != nil {
		w.abortLocked()
		return core.Entry{}, "", e
	}

	var queuedEntryID, queuedVersion int64
	var queuedModTime time.Time
	tx, e := s.db.BeginTx(c, nil)
	if e == nil {
		defer tx.Rollback()
		j, err := s.intentIn(c, tx, w.id)
		if err != nil {
			e = err
		} else {
			queuedModTime = time.Unix(0, j.mtime)
			placeholder := core.PartsManifest{
				Version:     1,
				LogicalSize: w.count,
				Policy:      core.UploadPolicy{Format: "bmp", PartSize: max(int64(1), w.count)},
				Parts: []core.ObjectPart{{
					Plan:        core.PartPlan{Index: 0, Offset: 0, Length: w.count, Kind: "bmp", Budget: max(int64(1), w.count)},
					UploadState: "queued",
				}},
				Pending: true,
			}
			raw, manifestErr := manifestJSON(placeholder)
			if manifestErr != nil {
				e = manifestErr
			} else {
				res, insertErr := tx.ExecContext(c, "INSERT INTO objects(account,remote,dedup,sha1,size,format,off,length,unused_at,state,parts) VALUES(?,?,'','',?,'parts-v1',0,?,0,'staging',?)", j.album.AccountID, "group:"+w.id, w.count, w.count, raw)
				if insertErr != nil {
					e = insertErr
				} else {
					oid, idErr := res.LastInsertId()
					if idErr != nil {
						e = idErr
					} else if asynchronous && w.durable {
						queuedEntryID = j.expectedID
						queuedVersion = j.expectedVersion + 1
						if j.expectedID == 0 {
							parent, parentErr := lookup(c, tx, path.Dir(w.p))
							if parentErr != nil || !parent.IsDir {
								e = core.ErrConflict
							} else {
								entryResult, entryErr := tx.ExecContext(c, `INSERT INTO entries(parent,name,dir,object,size,mtime,version,content_type) VALUES(?,?,0,?,?,?,1,?)`, parent.ID, path.Base(w.p), oid, w.count, j.mtime, j.ct)
								if entryErr != nil {
									e = entryErr
								} else {
									queuedEntryID, e = entryResult.LastInsertId()
									queuedVersion = 1
									if e == nil {
										e = touchAncestors(c, tx, parent.ID)
									}
								}
							}
						}
						if e == nil {
							_, e = tx.ExecContext(c, "UPDATE jobs SET object=?,state='sealed',length=?,updated=?,durable=1 WHERE id=? AND state='receiving'", oid, w.count, time.Now().UnixNano(), w.id)
						}
					} else {
						_, e = tx.ExecContext(c, "UPDATE jobs SET object=?,state='sealed',length=?,updated=? WHERE id=? AND state='receiving'", oid, w.count, time.Now().UnixNano(), w.id)
					}
				}
			}
			if e == nil && w.resumable {
				_, e = tx.ExecContext(c, "DELETE FROM upload_sessions WHERE job=?", w.id)
			}
		}
		if e == nil {
			e = tx.Commit()
		}
	}
	if e != nil {
		w.abortLocked()
		return core.Entry{}, "", e
	}
	// The raw spool, placeholder manifest and sealed job are durable before any
	// carrier packing or remote mutation.
	w.done = true
	defer w.detach()
	if asynchronous {
		entry := core.Entry{Path: w.p, Name: path.Base(w.p), Size: w.count, ModTime: time.Now(), ContentType: w.opts.ContentType}
		if w.opts.ModTime != nil {
			entry.ModTime = *w.opts.ModTime
		}
		if w.durable {
			entry.ID = queuedEntryID
			entry.Version = queuedVersion
			entry.ModTime = queuedModTime
		}
		s.signalWork()
		return entry, w.id, nil
	}
	entry, e := s.finish(c, w.id)
	if e == nil {
		w.result = entry
	} else {
		s.failJob(w.id, e)
	}
	s.cleanupJob(w.id)
	return entry, "", e
}

func syncFile(p string) error {
	f, e := os.OpenFile(p, os.O_RDWR, 0)
	if e != nil {
		return e
	}
	defer f.Close()
	return f.Sync()
}

func syncDirectory(p string) error {
	// Windows has no directory FlushFileBuffers through os.File.Sync.
	if runtime.GOOS == "windows" {
		return nil
	}
	f, e := os.Open(p)
	if e != nil {
		return e
	}
	defer f.Close()
	return f.Sync()
}

func sameCarrier(a, b core.Carrier) bool {
	return a.Format != "" && a.Format == b.Format && a.Size >= 0 && a.Size < 1<<63-1 && a.Size == b.Size && a.PayloadOffset >= 0 && a.PayloadOffset == b.PayloadOffset && a.PayloadSize >= 0 && a.PayloadSize == b.PayloadSize && a.PayloadOffset <= a.Size && a.PayloadSize <= a.Size-a.PayloadOffset && (a.SHA1 == "" || b.SHA1 == "" || strings.EqualFold(a.SHA1, b.SHA1))
}

func (s *Store) inspectCarrier(p string, expected core.Carrier) error {
	info, e := os.Stat(p)
	if e != nil {
		return e
	}
	if !info.Mode().IsRegular() || info.Size() != expected.Size {
		return core.ErrInvalid
	}
	c, e := s.cfg.Packer.Inspect(p)
	if e != nil {
		return safeError(e, "inspect carrier")
	}
	if !sameCarrier(expected, c) {
		return core.ErrInvalid
	}
	return nil
}

// maxParallelPartUploads bounds concurrent pack+upload workers per file. Each
// worker owns a private part index and temporary file; only the calling goroutine
// mutates the manifest and writes SQLite, keeping receipts race-free and durable.
const maxParallelPartUploads = 3

type partBatchResult struct {
	index   int
	carrier core.Carrier
	remote  core.RemoteObject
	err     error
}

func (s *Store) packOnePart(ctx context.Context, spool, dst string, plan core.PartPlan) (core.Carrier, error) {
	// Packing has no durable SHA-1 receipt yet. Rebuild known-unsent output
	// from the full raw spool; Inspect intentionally never hashes payloads.
	for _, p := range []string{dst + ".packing", dst} {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return core.Carrier{}, safeError(err, "discard unsealed part")
		}
	}
	carrier, err := s.cfg.Packer.PackPart(ctx, spool, dst, plan)
	if err != nil {
		return core.Carrier{}, safeError(err, "pack part")
	}
	carrier.Path = dst
	if err = syncFile(dst); err == nil {
		err = syncDirectory(filepath.Dir(dst))
	}
	if err == nil {
		err = s.inspectCarrier(dst, carrier)
	}
	if err != nil {
		return core.Carrier{}, safeError(err, "seal part")
	}
	return carrier, nil
}

func (s *Store) uploadParts(ctx context.Context, id string, j intent, o objectRecord) error {
	if j.spool != filepath.Join(s.cfg.DataDir, "temp", id+".raw") {
		return core.ErrInvalid
	}
	count := len(o.manifest.Parts)
	dsts := make([]string, count)
	todo := make([]int, 0, count)
	for i := 0; i < count; i++ {
		state := o.manifest.Parts[i].UploadState
		switch state {
		case "confirmed":
			continue
		case "uploading", "uncertain":
			// Fail closed before starting any new upload in this job.
			return core.ErrUncertain
		case "queued", "packing", "sealed":
		default:
			return core.ErrInvalid
		}
		dst, err := s.partPath(id, i)
		if err != nil {
			return err
		}
		dsts[i] = dst
		todo = append(todo, i)
	}

	for start := 0; start < len(todo); start += maxParallelPartUploads {
		if err := ctx.Err(); err != nil {
			return err
		}
		end := min(start+maxParallelPartUploads, len(todo))
		batch := todo[start:end]

		// Stage 1: pack unsealed parts concurrently into disjoint carrier files.
		var packIdx []int
		needPersist := false
		for _, i := range batch {
			p := &o.manifest.Parts[i]
			p.Carrier.Path = dsts[i]
			if p.UploadState == "sealed" {
				continue
			}
			p.UploadState = "packing"
			packIdx = append(packIdx, i)
			needPersist = true
		}
		if needPersist {
			if err := saveManifest(ctx, s.db, o); err != nil {
				return err
			}
		}
		packResults := make(chan partBatchResult, len(packIdx))
		for _, i := range packIdx {
			go func(i int, plan core.PartPlan, dst string) {
				carrier, err := s.packOnePart(ctx, j.spool, dst, plan)
				packResults <- partBatchResult{index: i, carrier: carrier, err: err}
			}(i, o.manifest.Parts[i].Plan, dsts[i])
		}
		var packErr error
		for range packIdx {
			res := <-packResults
			p := &o.manifest.Parts[res.index]
			if res.err != nil {
				p.UploadState = "queued"
				if packErr == nil {
					packErr = res.err
				}
				continue
			}
			candidate := *p
			candidate.Carrier = res.carrier
			if !validPartCarrier(candidate) {
				p.UploadState = "queued"
				if packErr == nil {
					packErr = core.ErrInvalid
				}
				continue
			}
			p.Carrier = res.carrier
			p.Carrier.Path = dsts[res.index]
			p.UploadState = "sealed"
		}
		if len(packIdx) > 0 {
			_ = saveManifest(context.Background(), s.db, o)
		}
		if packErr != nil {
			return packErr
		}
		for _, i := range batch {
			p := &o.manifest.Parts[i]
			if p.UploadState != "sealed" {
				return core.ErrInvalid
			}
			p.Carrier.Path = dsts[i]
			if err := s.inspectCarrier(dsts[i], p.Carrier); err != nil {
				return safeError(err, "sealed part")
			}
		}

		// Stage 2: durably mark the whole batch uploading before any remote request.
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		for _, i := range batch {
			o.manifest.Parts[i].UploadState = "uploading"
		}
		err = saveManifest(ctx, tx, o)
		if err == nil {
			_, err = tx.ExecContext(ctx, "UPDATE jobs SET state='uploading',album=?,updated=? WHERE id=?", j.album.ID, time.Now().UnixNano(), id)
		}
		if err == nil {
			err = tx.Commit()
		}
		if err != nil {
			_ = tx.Rollback()
			return err
		}

		// Stage 3: upload the batch concurrently. Workers only touch their own
		// file and immutable inputs and report back over a buffered channel.
		workCtx, cancelWork := context.WithCancel(ctx)
		uploadResults := make(chan partBatchResult, len(batch))
		for _, i := range batch {
			carrier := o.manifest.Parts[i].Carrier
			go func(i int, carrier core.Carrier) {
				remote, uploadErr := s.cfg.Backend.Upload(workCtx, core.UploadRequest{OperationID: fmt.Sprintf("%s.%d", id, i), Album: j.album, Carrier: carrier, Filename: path.Base(j.p)})
				uploadResults <- partBatchResult{index: i, remote: remote, err: uploadErr}
			}(i, carrier)
		}
		collected := make(map[int]partBatchResult, len(batch))
		for range batch {
			res := <-uploadResults
			collected[res.index] = res
		}
		siblingCanceled := workCtx.Err() != nil && ctx.Err() == nil
		cancelWork()

		// Stage 4: journal every confirmed receipt before reporting any error.
		var firstErr error
		stateDirty := false
		for _, i := range batch {
			res := collected[i]
			p := &o.manifest.Parts[i]
			if res.err == nil {
				if err := s.recordUpload(j, o, i, res.remote); err != nil && firstErr == nil {
					firstErr = core.ErrUncertain
				}
				continue
			}
			p.UploadState = "sealed"
			stateDirty = true
			uncertain := unknownResult(ctx, res.err)
			if siblingCanceled && errors.Is(res.err, context.Canceled) && !errors.Is(res.err, core.ErrUncertain) {
				uncertain = false
			}
			if uncertain {
				p.UploadState = "uncertain"
			}
			if firstErr == nil {
				diagnostic := safeError(res.err, "upload")
				if uncertain {
					diagnostic = errors.Join(core.ErrUncertain, diagnostic)
				}
				firstErr = diagnostic
			}
		}
		if firstErr != nil {
			if stateDirty {
				if saveErr := saveManifest(context.Background(), s.db, o); saveErr != nil {
					return core.ErrUncertain
				}
			}
			return firstErr
		}
	}
	return nil
}

func (s *Store) finish(ctx context.Context, id string) (core.Entry, error) {
	j, err := s.intent(ctx, id)
	if err != nil {
		return core.Entry{}, err
	}
	if j.state != "sealed" && j.state != "uploading" && j.state != "uploaded" && j.state != "attaching" && j.state != "attached" {
		return core.Entry{}, core.ErrConflict
	}
	if err = ctx.Err(); err != nil {
		return core.Entry{}, err
	}
	bucket, err := s.bucket(ctx, j.p)
	if err != nil {
		return core.Entry{}, err
	}
	if bucket.Album.AccountID != j.album.AccountID || (j.album.ID != "" && j.album.ID != bucket.Album.ID) {
		return core.Entry{}, core.ErrConflict
	}
	j.album = bucket.Album
	o, err := s.object(ctx, j.object.Int64)
	if err != nil {
		return core.Entry{}, err
	}
	if o.manifest.Pending {
		policy, planErr := s.cfg.UploadPolicy(ctx)
		if planErr != nil || !validPolicy(policy) {
			if planErr == nil {
				planErr = core.ErrInvalid
			}
			return core.Entry{}, safeError(planErr, "upload policy")
		}
		plans, planErr := s.cfg.Packer.Plan(o.manifest.LogicalSize, policy)
		manifest := core.PartsManifest{Version: 1, LogicalSize: o.manifest.LogicalSize, Policy: policy, Parts: make([]core.ObjectPart, len(plans))}
		for i, plan := range plans {
			manifest.Parts[i] = core.ObjectPart{Plan: plan, UploadState: "queued"}
		}
		if planErr == nil {
			planErr = validateManifest(manifest, o.account, false)
		}
		if planErr != nil {
			return core.Entry{}, safeError(planErr, "plan upload")
		}
		o.manifest = manifest
		tx, txErr := s.db.BeginTx(ctx, nil)
		if txErr != nil {
			return core.Entry{}, txErr
		}
		if txErr = saveManifest(ctx, tx, o); txErr == nil {
			txErr = tx.Commit()
		} else {
			_ = tx.Rollback()
		}
		if txErr != nil {
			return core.Entry{}, txErr
		}
	}
	if o.account != j.album.AccountID || o.manifest.LogicalSize != j.carrier.PayloadSize || o.manifest.LogicalSize > s.cfg.MaxFileSize || (o.state != "staging" && o.state != "live") {
		return core.Entry{}, core.ErrInvalid
	}
	if err = s.uploadParts(ctx, id, j, o); err != nil {
		return core.Entry{}, err
	}
	if err = validateManifest(o.manifest, o.account, true); err != nil {
		return core.Entry{}, err
	}
	if err = ctx.Err(); err != nil {
		return core.Entry{}, err
	}
	if _, err = s.db.ExecContext(ctx, "UPDATE jobs SET state='uploaded',updated=? WHERE id=?", time.Now().UnixNano(), id); err != nil {
		return core.Entry{}, err
	}
	binding, err := s.ensureAlbum(ctx, bucket, o, id)
	if err != nil {
		return core.Entry{}, err
	}
	j.album = binding.album
	if err = s.attachObject(ctx, j.album, o.id, true); err != nil {
		return core.Entry{}, err
	}
	if err = s.setJob(ctx, id, "attached", ""); err != nil {
		return core.Entry{}, err
	}
	if err = ctx.Err(); err != nil {
		return core.Entry{}, err
	}
	return s.publish(ctx, j)
}

var _ core.WriteSession = (*writeSession)(nil)
var _ core.QueuedWriteSession = (*writeSession)(nil)
