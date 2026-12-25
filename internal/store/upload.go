package store

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"io"
	"os"
	pathpkg "path"
	"path/filepath"
	"strings"
	"time"

	"guludrive/core"
)

const uploadSessionTTL = 24 * time.Hour

func validUploadID(id string) bool {
	decoded, err := hex.DecodeString(id)
	return err == nil && len(decoded) == 16 && strings.ToLower(id) == id
}

func (s *Store) BeginUpload(ctx context.Context, p string, options core.WriteOptions) (core.UploadTask, error) {
	if options.ExpectedLength < 0 || options.ExpectedLength > s.cfg.MaxFileSize {
		return core.UploadTask{}, core.ErrInvalid
	}
	w, err := s.beginWrite(ctx, p, options, true, true)
	if err != nil {
		return core.UploadTask{}, err
	}
	return s.GetUpload(ctx, w.(*writeSession).id)
}

func (s *Store) AppendUpload(ctx context.Context, id string, offset, length int64, body io.Reader) (core.UploadTask, error) {
	if !validUploadID(id) || offset < 0 || length <= 0 || length > core.MaxUploadChunkSize || body == nil {
		return core.UploadTask{}, core.ErrInvalid
	}
	w, err := s.openUpload(ctx, id)
	if err != nil {
		return core.UploadTask{}, err
	}
	return w.append(ctx, offset, length, body)
}

func (s *Store) CompleteUpload(ctx context.Context, id string) (core.UploadTask, error) {
	if !validUploadID(id) {
		return core.UploadTask{}, core.ErrInvalid
	}
	task, err := s.GetUpload(ctx, id)
	if err != nil {
		return core.UploadTask{}, err
	}
	if task.State != "receiving" {
		return task, nil
	}

	checkCtx, done, err := s.start(ctx)
	if err != nil {
		return core.UploadTask{}, err
	}
	var expires int64
	err = s.db.QueryRowContext(checkCtx, "SELECT expires FROM upload_sessions WHERE job=?", id).Scan(&expires)
	done()
	if err == sql.ErrNoRows || (err == nil && expires <= time.Now().UnixNano()) {
		return core.UploadTask{}, core.ErrNotFound
	}
	if err != nil {
		return core.UploadTask{}, err
	}
	if task.Offset != task.Size {
		return task, core.ErrPrecondition
	}
	w, err := s.openUpload(ctx, id)
	if err != nil {
		return core.UploadTask{}, err
	}
	if _, _, err = w.CommitAsync(ctx); err != nil {
		if task, statusErr := s.GetUpload(ctx, id); statusErr == nil {
			switch task.State {
			case "sealed", "uploading", "uploaded", "attaching", "attached", "published", "uncertain":
				return task, nil
			}
		}
		return core.UploadTask{}, err
	}
	return s.GetUpload(ctx, id)
}

// Failed and conflict jobs are terminal and no longer reserve their path. Uncertain
// jobs stay protected because the remote mutation may have succeeded.
func (s *Store) hasUnpublishedWrite(ctx context.Context, p string) (bool, error) {
	var blocked bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM jobs WHERE kind='write' AND state NOT IN ('published','aborted','failed','conflict')
		AND (path=? OR substr(path,1,length(?)+1)=?||'/')
	)`, p, p, p).Scan(&blocked)
	return blocked, err
}

func (s *Store) GetUpload(ctx context.Context, id string) (core.UploadTask, error) {
	if !validUploadID(id) {
		return core.UploadTask{}, core.ErrInvalid
	}
	c, done, err := s.start(ctx)
	if err != nil {
		return core.UploadTask{}, err
	}
	defer done()
	s.stateMu.Lock()
	var session *writeSession
	for w := range s.sessions {
		if w.id == id && w.resumable {
			session = w
			break
		}
	}
	s.stateMu.Unlock()
	if session != nil {
		session.mu.Lock()
		defer session.mu.Unlock()
	}
	return s.uploadTask(c, id)
}

func (s *Store) uploadTask(ctx context.Context, id string) (core.UploadTask, error) {
	var task core.UploadTask
	var kind, spool string
	var updated, length int64
	var expected sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT j.id,j.kind,j.path,j.state,j.updated,j.length,j.spool,u.expected_length
FROM jobs j LEFT JOIN upload_sessions u ON u.job=j.id WHERE j.id=?`, id).Scan(&task.ID, &kind, &task.Path, &task.State, &updated, &length, &spool, &expected)
	if err == sql.ErrNoRows || (err == nil && kind != "write") {
		return core.UploadTask{}, core.ErrNotFound
	}
	if err != nil {
		return core.UploadTask{}, err
	}
	task.Updated = time.Unix(0, updated).UTC()
	task.Size, task.Offset = length, length
	if task.State == "receiving" {
		if !expected.Valid {
			return core.UploadTask{}, core.ErrNotFound
		}
		task.Size = expected.Int64
		info, statErr := os.Lstat(spool)
		if statErr != nil {
			return core.UploadTask{}, core.ErrNotFound
		}
		if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Size() < 0 || info.Size() > task.Size {
			return core.UploadTask{}, core.ErrInvalid
		}
		task.Offset = info.Size()
	}
	return task, nil
}

func (s *Store) openUpload(ctx context.Context, id string) (*writeSession, error) {
	c, done, err := s.start(ctx)
	if err != nil {
		return nil, err
	}
	defer done()
	s.stateMu.Lock()
	for w := range s.sessions {
		if w.id == id && w.resumable {
			s.stateMu.Unlock()
			return w, nil
		}
	}
	s.stateMu.Unlock()

	var p, state, spool, contentType string
	var expectedID, expectedVersion, mtime, expectedLength, bucketID int64
	err = s.db.QueryRowContext(c, `SELECT j.path,j.state,j.spool,j.expected_id,j.expected_version,j.content_type,j.mtime,u.expected_length,u.bucket_id
FROM jobs j JOIN upload_sessions u ON u.job=j.id WHERE j.id=? AND j.kind='write'`, id).Scan(&p, &state, &spool, &expectedID, &expectedVersion, &contentType, &mtime, &expectedLength, &bucketID)
	if err == sql.ErrNoRows {
		return nil, core.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if state != "receiving" || expectedLength < 0 || expectedLength > s.cfg.MaxFileSize {
		return nil, core.ErrConflict
	}
	wantSpool := filepath.Join(s.cfg.DataDir, "temp", id+".raw")
	if spool != wantSpool {
		return nil, core.ErrInvalid
	}
	info, err := os.Lstat(spool)
	if err != nil {
		return nil, core.ErrNotFound
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Size() < 0 || info.Size() > expectedLength {
		return nil, core.ErrInvalid
	}
	f, err := os.OpenFile(spool, os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if _, err = f.Seek(0, io.SeekEnd); err != nil {
		f.Close()
		return nil, err
	}
	canonical, err := core.NormalizePath(p)
	if err != nil || canonical != p || p == "/" || pathpkg.Dir(p) == "/" {
		f.Close()
		return nil, core.ErrInvalid
	}
	bucket, err := s.bucket(c, p)
	if err != nil || bucket.ID != bucketID {
		f.Close()
		return nil, core.ErrConflict
	}
	modTime := time.Unix(0, mtime)
	options := core.WriteOptions{ExpectedLength: expectedLength, ContentType: contentType, ModTime: &modTime, IfNoneMatch: expectedID == 0}
	if expectedID > 0 {
		options.ExpectedID, options.ExpectedVersion = &expectedID, &expectedVersion
	}
	sessionCtx, cancel := context.WithCancel(s.ctx)
	w := &writeSession{s: s, id: id, p: p, bucketID: bucket.ID, f: f, opts: options, count: info.Size(), ctx: sessionCtx, cancel: cancel, resumable: true, durable: true}
	s.stateMu.Lock()
	if s.closed {
		s.stateMu.Unlock()
		cancel()
		f.Close()
		return nil, core.ErrBusy
	}
	for existing := range s.sessions {
		if existing.id == id && existing.resumable {
			s.stateMu.Unlock()
			cancel()
			f.Close()
			return existing, nil
		}
	}
	s.sessions[w] = struct{}{}
	s.stateMu.Unlock()
	return w, nil
}

func (w *writeSession) append(ctx context.Context, offset, length int64, body io.Reader) (core.UploadTask, error) {
	s := w.s
	c, done, err := s.start(ctx)
	if err != nil {
		return core.UploadTask{}, err
	}
	defer done()
	c, cancel := context.WithCancel(c)
	stop := context.AfterFunc(w.ctx, cancel)
	defer func() { stop(); cancel() }()
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.done || !w.resumable {
		return core.UploadTask{}, core.ErrConflict
	}
	if err = w.ctx.Err(); err != nil {
		return core.UploadTask{}, err
	}
	if offset != w.count {
		return core.UploadTask{}, core.ErrPrecondition
	}
	if length > w.opts.ExpectedLength-w.count {
		return core.UploadTask{}, core.ErrInvalid
	}
	var expires int64
	if err = s.db.QueryRowContext(c, "SELECT expires FROM upload_sessions WHERE job=?", w.id).Scan(&expires); err != nil {
		return core.UploadTask{}, core.ErrNotFound
	}
	if expires <= time.Now().UnixNano() {
		_ = w.abortLocked()
		return core.UploadTask{}, core.ErrNotFound
	}
	n, readErr := io.CopyN(w.f, uploadContextReader{ctx: c, r: body}, length)
	w.count += n
	if syncErr := w.f.Sync(); syncErr != nil {
		_ = w.abortLocked()
		return core.UploadTask{}, syncErr
	}
	if n > 0 {
		res, updateErr := s.db.ExecContext(c, "UPDATE upload_sessions SET expires=? WHERE job=? AND expires>?", time.Now().Add(uploadSessionTTL).UnixNano(), w.id, time.Now().UnixNano())
		if updateErr != nil {
			return core.UploadTask{}, updateErr
		}
		if changed, rowsErr := res.RowsAffected(); rowsErr != nil || changed != 1 {
			_ = w.abortLocked()
			return core.UploadTask{}, core.ErrNotFound
		}
		_, updateErr = s.db.ExecContext(c, "UPDATE jobs SET updated=? WHERE id=? AND state='receiving'", time.Now().UnixNano(), w.id)
		if updateErr != nil {
			return core.UploadTask{}, updateErr
		}
	}
	task, statusErr := s.uploadTask(c, w.id)
	if statusErr != nil {
		return core.UploadTask{}, statusErr
	}
	if readErr != nil {
		if readErr == io.EOF {
			readErr = io.ErrUnexpectedEOF
		}
		return task, readErr
	}
	if n != length {
		return task, io.ErrUnexpectedEOF
	}
	return task, nil
}

type uploadContextReader struct {
	ctx context.Context
	r   io.Reader
}

func (r uploadContextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}

func (s *Store) CancelUpload(ctx context.Context, id string) error {
	if !validUploadID(id) {
		return core.ErrInvalid
	}
	task, err := s.GetUpload(ctx, id)
	if err != nil {
		return err
	}
	if task.State != "receiving" {
		return core.ErrConflict
	}
	w, err := s.openUpload(ctx, id)
	if err != nil {
		return err
	}
	return w.Abort()
}

func (s *Store) signalWork() {
	select {
	case s.workWake <- struct{}{}:
	default:
	}
}

func (s *Store) processPending(ctx context.Context) {
	rows, err := s.db.QueryContext(ctx, "SELECT id FROM jobs WHERE kind='write' AND state IN ('sealed','uploading','uploaded','attaching','attached') ORDER BY created,id")
	if err != nil {
		return
	}
	var ids []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return
	}
	for _, id := range ids {
		if ctx.Err() != nil {
			return
		}
		c, done, startErr := s.mutation(ctx)
		if startErr != nil {
			return
		}
		var finishErr error
		for attempt := 0; attempt < 3; attempt++ {
			_, finishErr = s.finish(c, id)
			if finishErr == nil || ctx.Err() != nil || !s.safePendingRetry(c, id, finishErr) || attempt == 2 {
				break
			}
			delay := time.Duration(100*(attempt+1)) * time.Millisecond
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				done()
				return
			case <-timer.C:
			}
		}
		if finishErr != nil {
			if ctx.Err() != nil {
				done()
				return
			}
			s.failJob(id, finishErr)
		}
		s.cleanupJob(id)
		done()
	}
}
func (s *Store) safePendingRetry(ctx context.Context, id string, err error) bool {
	if err == nil || errors.Is(err, core.ErrUncertain) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	j, err := s.intent(ctx, id)
	if err != nil || (j.state != "sealed" && j.state != "uploading") || !j.object.Valid {
		return false
	}
	o, err := s.object(ctx, j.object.Int64)
	if err != nil {
		return false
	}
	for _, part := range o.manifest.Parts {
		if part.UploadState == "uploading" || part.UploadState == "uncertain" || part.AlbumState == "attaching" || part.AlbumState == "uncertain" {
			return false
		}
	}
	for _, states := range o.manifest.AlbumStates {
		for _, state := range states {
			if state == "attaching" || state == "uncertain" {
				return false
			}
		}
	}
	return true
}


func (s *Store) expireUploadSessions(ctx context.Context) {
	rows, err := s.db.QueryContext(ctx, "SELECT job FROM upload_sessions WHERE expires<=? ORDER BY job", time.Now().UnixNano())
	if err != nil {
		return
	}
	var ids []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return
	}
	for _, id := range ids {
		w, openErr := s.openUpload(ctx, id)
		if openErr != nil {
			continue
		}
		w.mu.Lock()
		var expires int64
		if queryErr := s.db.QueryRowContext(ctx, "SELECT expires FROM upload_sessions WHERE job=?", id).Scan(&expires); queryErr == nil && expires <= time.Now().UnixNano() {
			_ = w.abortLocked()
		}
		w.mu.Unlock()
	}
}
