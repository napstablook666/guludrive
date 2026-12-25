package store

import (
	"bytes"
	"context"
	"crypto/sha1"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"guludrive/core"
	"guludrive/internal/database"
)

// Tiny deterministic carriers keep the segmented VFS smoke tests independent
// of production format thresholds and never contact a real account.
type fakePacker struct{}

func (fakePacker) Plan(size int64, policy core.UploadPolicy) ([]core.PartPlan, error) {
	if size < 0 || !validPolicy(policy) {
		return nil, core.ErrInvalid
	}
	var plans []core.PartPlan
	for offset := int64(0); offset < size || len(plans) == 0; {
		n := min(int64(4), size-offset)
		plans = append(plans, core.PartPlan{Index: len(plans), Offset: offset, Length: n, Kind: "bmp", Budget: 64})
		offset += n
		if offset == size {
			break
		}
	}
	return plans, nil
}
func (fakePacker) PackPart(ctx context.Context, src, dst string, p core.PartPlan) (core.Carrier, error) {
	if err := ctx.Err(); err != nil {
		return core.Carrier{}, err
	}
	f, err := os.Open(src)
	if err != nil {
		return core.Carrier{}, err
	}
	defer f.Close()
	data := make([]byte, p.Length+12)
	binary.LittleEndian.PutUint64(data, uint64(p.Length))
	if _, err = io.ReadFull(io.NewSectionReader(f, p.Offset, p.Length), data[8:8+p.Length]); err != nil {
		return core.Carrier{}, err
	}
	if err = os.WriteFile(dst+".packing", data, 0600); err != nil {
		return core.Carrier{}, err
	}
	if err = os.Rename(dst+".packing", dst); err != nil {
		return core.Carrier{}, err
	}
	c, err := (fakePacker{}).Inspect(dst)
	sum := sha1.Sum(data)
	c.SHA1 = hex.EncodeToString(sum[:])
	return c, err
}
func (fakePacker) Inspect(path string) (core.Carrier, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return core.Carrier{}, err
	}
	if len(b) < 12 {
		return core.Carrier{}, core.ErrInvalid
	}
	n := binary.LittleEndian.Uint64(b)
	if n > uint64(len(b)-12) || n != uint64(len(b)-12) {
		return core.Carrier{}, core.ErrInvalid
	}
	return core.Carrier{Path: path, Format: "test-bmp-v1", Size: int64(len(b)), PayloadOffset: 8, PayloadSize: int64(n)}, nil
}


type slowPlanPacker struct {
	fakePacker
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (p *slowPlanPacker) Plan(size int64, policy core.UploadPolicy) ([]core.PartPlan, error) {
	p.once.Do(func() { close(p.started) })
	<-p.release
	return p.fakePacker.Plan(size, policy)
}
type slowPackPacker struct {
	fakePacker
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (p *slowPackPacker) PackPart(ctx context.Context, src, dst string, plan core.PartPlan) (core.Carrier, error) {
	p.once.Do(func() { close(p.started) })
	select {
	case <-p.release:
	case <-ctx.Done():
		return core.Carrier{}, ctx.Err()
	}
	return p.fakePacker.PackPart(ctx, src, dst, plan)
}


type flakyPacker struct {
	fakePacker
	mu       sync.Mutex
	failures int
}

func (p *flakyPacker) PackPart(ctx context.Context, src, dst string, plan core.PartPlan) (core.Carrier, error) {
	p.mu.Lock()
	if p.failures > 0 {
		p.failures--
		p.mu.Unlock()
		return core.Carrier{}, errors.New("temporary packer failure")
	}
	p.mu.Unlock()
	return p.fakePacker.PackPart(ctx, src, dst, plan)
}
type fakeAccounts struct{ selected string }

func (a *fakeAccounts) Accounts(ctx context.Context) ([]core.Account, error) {
	return []core.Account{{ID: "account-a", Selected: a.selected != "account-b"}, {ID: "account-b", Selected: a.selected == "account-b"}}, ctx.Err()
}
func (*fakeAccounts) Login(context.Context, string) (core.Account, error) {
	return core.Account{}, core.ErrUnsupported
}
func (a *fakeAccounts) Select(_ context.Context, id string) error { a.selected = id; return nil }
func (*fakeAccounts) Remove(context.Context, string) error        { return core.ErrUnsupported }

type rangeCall struct {
	object         core.RemoteObject
	offset, length int64
}
type albumCall struct {
	album   core.AlbumRef
	objects []core.RemoteObject
}
type fakeBackend struct {
	mu                  sync.Mutex
	data                map[string][]byte
	uploads             []core.RemoteObject
	albums, attachments []albumCall
	opens               []rangeCall
	trashes             []core.RemoteObject
	uploadErr           func(core.UploadRequest) error
	afterUpload         func(core.RemoteObject)
	attachErr           error
	createErr           error
	beforeCreate        func(core.RemoteObject)
	trashErr            map[string]error
	openRange           func(context.Context, core.RemoteObject, int64, int64) (io.ReadCloser, error)
	prepareURL          func(context.Context, core.RemoteObject) (string, error)
}

func (b *fakeBackend) Upload(ctx context.Context, r core.UploadRequest) (core.RemoteObject, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return core.RemoteObject{}, err
	}
	if b.uploadErr != nil {
		if err := b.uploadErr(r); err != nil {
			return core.RemoteObject{}, err
		}
	}
	if r.Carrier.SHA1 == "" {
		return core.RemoteObject{}, core.ErrInvalid
	}
	data, err := os.ReadFile(r.Carrier.Path)
	if err != nil {
		return core.RemoteObject{}, err
	}
	o := core.RemoteObject{ID: fmt.Sprintf("remote-%d", len(b.uploads)+1), AccountID: r.Album.AccountID, DedupKey: r.Carrier.SHA1, SHA1: r.Carrier.SHA1, Size: int64(len(data))}
	b.uploads = append(b.uploads, o)
	b.data[o.ID] = data
	if b.afterUpload != nil {
		b.afterUpload(o)
	}
	return o, nil
}
func (b *fakeBackend) CreateAlbum(ctx context.Context, name string, objects []core.RemoteObject) (core.AlbumRef, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(objects) == 0 || len(objects) > 500 {
		return core.AlbumRef{}, core.ErrInvalid
	}
	a := core.AlbumRef{ID: "album-" + name, AccountID: objects[0].AccountID}
	for _, o := range objects {
		if _, ok := b.data[o.ID]; !ok || o.AccountID != a.AccountID {
			return core.AlbumRef{}, core.ErrInvalid
		}
	}
	b.albums = append(b.albums, albumCall{a, append([]core.RemoteObject(nil), objects...)})
	if b.beforeCreate != nil {
		b.beforeCreate(objects[0])
	}
	if b.createErr != nil {
		return core.AlbumRef{}, b.createErr
	}
	return a, ctx.Err()
}
func (b *fakeBackend) AddToAlbum(ctx context.Context, a core.AlbumRef, objects []core.RemoteObject) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(objects) == 0 || len(objects) > 500 {
		return core.ErrInvalid
	}
	for _, o := range objects {
		if o.AccountID != a.AccountID {
			return core.ErrInvalid
		}
	}
	b.attachments = append(b.attachments, albumCall{a, append([]core.RemoteObject(nil), objects...)})
	if b.attachErr != nil {
		return b.attachErr
	}
	return ctx.Err()
}
func (b *fakeBackend) DownloadURL(ctx context.Context, o core.RemoteObject) (string, error) {
	b.mu.Lock()
	prepare := b.prepareURL
	b.mu.Unlock()
	if prepare != nil {
		return prepare(ctx, o)
	}
	return "https://lh3.googleusercontent.com/" + o.ID, ctx.Err()
}
func (b *fakeBackend) OpenRange(ctx context.Context, o core.RemoteObject, offset, length int64) (io.ReadCloser, error) {
	b.mu.Lock()
	b.opens = append(b.opens, rangeCall{o, offset, length})
	fn := b.openRange
	data, ok := b.data[o.ID]
	b.mu.Unlock()
	if fn != nil {
		return fn(ctx, o, offset, length)
	}
	if !ok {
		return nil, core.ErrNotFound
	}
	if offset < 0 || length < 0 || offset > int64(len(data)) || length > int64(len(data))-offset {
		return nil, core.ErrInvalid
	}
	return io.NopCloser(bytes.NewReader(data[offset : offset+length])), ctx.Err()
}
func (b *fakeBackend) Trash(ctx context.Context, o core.RemoteObject) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if strings.HasPrefix(o.ID, "group:") {
		return errors.New("local group reached backend")
	}
	b.trashes = append(b.trashes, o)
	if err := b.trashErr[o.AccountID]; err != nil {
		return err
	}
	for _, r := range b.uploads {
		if r.AccountID == o.AccountID && (r.ID == o.ID || (o.DedupKey != "" && r.DedupKey == o.DedupKey)) {
			delete(b.data, r.ID)
		}
	}
	return ctx.Err()
}
func policy(context.Context) (core.UploadPolicy, error) {
	return core.UploadPolicy{Format: "bmp", PartSize: 150_000_000}, nil
}
func newTestStore(t *testing.T) (*Store, *fakeBackend) {
	t.Helper()
	dir := t.TempDir()
	db, err := database.Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return newTestStoreWithPacker(t, db, dir, &fakePacker{})
}

func newTestStoreWithPacker(t *testing.T, db *sql.DB, dir string, packer core.Packer) (*Store, *fakeBackend) {
	t.Helper()
	b := &fakeBackend{data: map[string][]byte{}, trashErr: map[string]error{}}
	s, err := Open(context.Background(), Config{DB: db, DataDir: dir, Backend: b, Accounts: &fakeAccounts{}, Packer: packer, UploadPolicy: policy})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if err = s.Mkdir(context.Background(), "/bucket"); err != nil {
		t.Fatal(err)
	}
	return s, b
}


func newTestStoreUsingPacker(t *testing.T, packer core.Packer) (*Store, *fakeBackend) {
	t.Helper()
	dir := t.TempDir()
	db, err := database.Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return newTestStoreWithPacker(t, db, dir, packer)
}
func writer(t *testing.T, s *Store, p, data string) core.WriteSession {
	t.Helper()
	w, err := s.BeginWrite(context.Background(), p, core.WriteOptions{ExpectedLength: int64(len(data))})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { w.Abort() })
	if _, err = io.WriteString(w, data); err != nil {
		t.Fatal(err)
	}
	return w
}
func put(t *testing.T, s *Store, p, data string) core.Entry {
	t.Helper()
	e, err := writer(t, s, p, data).Commit(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return e
}
func get(t *testing.T, s *Store, p string) string {
	t.Helper()
	r, _, err := s.Open(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
func objectAt(t *testing.T, s *Store, p string) objectRecord {
	t.Helper()
	n, err := lookup(context.Background(), s.db, p)
	if err != nil {
		t.Fatal(err)
	}
	o, err := s.object(context.Background(), n.object.Int64)
	if err != nil {
		t.Fatal(err)
	}
	return o
}
func reopen(t *testing.T, s *Store) *Store {
	t.Helper()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	next, err := Open(context.Background(), s.cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { next.Close() })
	return next
}
func emptySpool(t *testing.T, s *Store) {
	t.Helper()
	files, err := os.ReadDir(filepath.Join(s.cfg.DataDir, "temp"))
	if err != nil || len(files) != 0 {
		t.Fatal(files, err)
	}
}

func TestCommitAsyncVisibleBeforeBackendPublication(t *testing.T) {
	t.Run("create", func(t *testing.T) {
		testQueuedVisibility(t, false)
	})
	t.Run("overwrite", func(t *testing.T) {
		testQueuedVisibility(t, true)
	})
}

func testQueuedVisibility(t *testing.T, overwrite bool) {
	t.Helper()
	s, backend := newTestStore(t)
	neighbor := writer(t, s, "/bucket/z.bin", "neighbor")
	if _, err := neighbor.Commit(context.Background()); err != nil {
		t.Fatal("seed neighboring file", err)
	}
	if overwrite {
		w := writer(t, s, "/bucket/queued.bin", "old payload")
		if _, err := w.Commit(context.Background()); err != nil {
			t.Fatal("seed existing file", err)
		}
	}

	started := make(chan struct{})
	release := make(chan struct{})
	var startOnce, releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	backend.mu.Lock()
	backend.uploadErr = func(core.UploadRequest) error {
		startOnce.Do(func() { close(started) })
		<-release
		return nil
	}
	backend.mu.Unlock()

	want := "queued payload"
	w, err := s.BeginQueuedWrite(context.Background(), "/bucket/queued.bin", core.WriteOptions{ExpectedLength: int64(len(want))})
	if err != nil {
		t.Fatal("begin queued write", err)
	}
	t.Cleanup(func() { _ = w.Abort() })
	if _, err = io.WriteString(w, want); err != nil {
		t.Fatal("write queued payload", err)
	}
	queued := w
	_, id, err := queued.CommitAsync(context.Background())
	if err != nil || !validUploadID(id) {
		t.Fatal("queue upload", id, err)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("background worker did not reach backend publication")
	}

	pending, err := s.Stat(context.Background(), "/bucket/queued.bin")
	if err != nil || pending.Size != int64(len(want)) || pending.ETag() == "" {
		t.Fatalf("queued file is not visible: entry=%+v err=%v", pending, err)
	}
	children, err := s.ReadDir(context.Background(), "/bucket")
	if err != nil {
		t.Fatal("list queued file", err)
	}
	for i := 1; i < len(children); i++ {
		if children[i-1].Name > children[i].Name {
			t.Fatalf("directory listing is not name-sorted: %q before %q", children[i-1].Name, children[i].Name)
		}
	}
	found := false
	for _, child := range children {
		if child.Path == pending.Path && child.ETag() == pending.ETag() {
			found = true
		}
	}
	if !found {
		t.Fatal("directory listing omitted queued file metadata")
	}
	reader, opened, err := s.Open(context.Background(), "/bucket/queued.bin")
	if err != nil {
		t.Fatal("open queued file", err)
	}
	data, readErr := io.ReadAll(reader)
	closeErr := reader.Close()
	if readErr != nil || closeErr != nil || string(data) != want || opened.ETag() != pending.ETag() {
		t.Fatalf("queued read: data=%q entry=%+v readErr=%v closeErr=%v", data, opened, readErr, closeErr)
	}

	unblock()
	waitForUploadState(t, s, id, "published")
	published, err := s.Stat(context.Background(), "/bucket/queued.bin")
	if err != nil || published.ETag() != pending.ETag() {
		t.Fatalf("publication changed queued validator: pending=%q published=%q err=%v", pending.ETag(), published.ETag(), err)
	}
	if got := get(t, s, "/bucket/queued.bin"); got != want {
		t.Fatalf("published payload %q, want %q", got, want)
	}
}

func TestCommitAsyncReturnsBeforeBackendPublication(t *testing.T) {
	s, backend := newTestStore(t)
	started := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	backend.mu.Lock()
	var startOnce sync.Once
	backend.uploadErr = func(core.UploadRequest) error {
		startOnce.Do(func() { close(started) })
		<-release
		return nil
	}
	backend.mu.Unlock()

	w := writer(t, s, "/bucket/queued.bin", "durable payload")
	queued, ok := w.(core.QueuedWriteSession)
	if !ok {
		t.Fatal("write session does not support durable asynchronous commit")
	}
	_, id, err := queued.CommitAsync(context.Background())
	if err != nil || !validUploadID(id) {
		t.Fatal("queue upload", id, err)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("background worker did not start backend publication")
	}
	pending, err := s.Stat(context.Background(), "/bucket/queued.bin")
	if err != nil || pending.Size != int64(len("durable payload")) || pending.ETag() == "" {
		t.Fatalf("unpublished upload is not visible: entry=%+v err=%v", pending, err)
	}
	unblock()
	waitForUploadState(t, s, id, "published")
	if got := get(t, s, "/bucket/queued.bin"); got != "durable payload" {
		t.Fatalf("published payload %q", got)
	}
}


func TestCommitAsyncReturnsBeforePackingPlan(t *testing.T) {
	packer := &slowPlanPacker{started: make(chan struct{}), release: make(chan struct{})}
	s, _ := newTestStoreUsingPacker(t, packer)
	w := writer(t, s, "/bucket/slow-plan.bin", "large payload")
	queued := w.(core.QueuedWriteSession)
	type result struct {
		id  string
		err error
	}
	resultCh := make(chan result, 1)
	go func() {
		_, id, err := queued.CommitAsync(context.Background())
		resultCh <- result{id: id, err: err}
	}()
	select {
	case <-packer.started:
	case <-time.After(2 * time.Second):
		close(packer.release)
		t.Fatal("worker did not start upload planning")
	}
	var id string
	select {
	case result := <-resultCh:
		id = result.id
		if result.err != nil || !validUploadID(id) {
			close(packer.release)
			t.Fatal("queue before packing", id, result.err)
		}
	case <-time.After(250 * time.Millisecond):
		close(packer.release)
		t.Fatal("CommitAsync waited for the packer plan")
	}
	close(packer.release)
	waitForUploadState(t, s, id, "published")
}

func TestCommitAsyncReturnsBeforeCarrierPacking(t *testing.T) {
	packer := &slowPackPacker{started: make(chan struct{}), release: make(chan struct{})}
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(packer.release) }) }
	defer release()
	s, _ := newTestStoreUsingPacker(t, packer)
	w := writer(t, s, "/bucket/slow-pack.bin", "carrier payload")
	resultCh := make(chan string, 1)
	go func() {
		_, id, err := w.(core.QueuedWriteSession).CommitAsync(context.Background())
		if err != nil {
			resultCh <- "error: " + err.Error()
			return
		}
		resultCh <- id
	}()
	select {
	case <-packer.started:
	case <-time.After(2 * time.Second):
		t.Fatal("worker did not start carrier packing")
	}
	var id string
	select {
	case id = <-resultCh:
		if !validUploadID(id) {
			t.Fatal("queue before packing", id)
		}
	case <-time.After(250 * time.Millisecond):
		t.Fatal("CommitAsync waited for carrier packing")
	}
	release()
	waitForUploadState(t, s, id, "published")
}

func TestWorkerRetriesSafePackingFailure(t *testing.T) {
	packer := &flakyPacker{failures: 1}
	s, _ := newTestStoreUsingPacker(t, packer)
	w := writer(t, s, "/bucket/retry-pack.bin", "retry payload")
	_, id, err := w.(core.QueuedWriteSession).CommitAsync(context.Background())
	if err != nil || !validUploadID(id) {
		t.Fatal("queue upload", id, err)
	}
	waitForUploadState(t, s, id, "published")
}

func TestWorkerDoesNotRetryUncertainMutation(t *testing.T) {
	s, backend := newTestStore(t)
	var attempts atomic.Int64
	backend.mu.Lock()
	backend.uploadErr = func(core.UploadRequest) error {
		attempts.Add(1)
		return core.ErrUncertain
	}
	backend.mu.Unlock()
	w := writer(t, s, "/bucket/uncertain-once.bin", "uncertain payload")
	_, id, err := w.(core.QueuedWriteSession).CommitAsync(context.Background())
	if err != nil {
		t.Fatal("queue uncertain upload", err)
	}
	waitForUploadState(t, s, id, "uncertain")
	if got := attempts.Load(); got != 1 {
		t.Fatalf("uncertain mutation attempted %d times", got)
	}
}


func TestResumableUploadSurvivesStoreRestart(t *testing.T) {
	s, backend := newTestStore(t)
	ctx := context.Background()
	task, err := s.BeginUpload(ctx, "/bucket/resumed.bin", core.WriteOptions{ExpectedLength: 6})
	if err != nil || task.State != "receiving" || task.Offset != 0 {
		t.Fatal("begin resumable upload", task, err)
	}
	if err := s.Remove(ctx, "/bucket"); !errors.Is(err, core.ErrConflict) {
		t.Fatal("bucket removal must preserve active resumable uploads", err)
	}
	s = reopen(t, s)
	task, err = s.AppendUpload(ctx, task.ID, 0, 3, strings.NewReader("ab"))
	if !errors.Is(err, io.ErrUnexpectedEOF) || task.Offset != 2 {
		t.Fatal("persist interrupted upload chunk", task, err)
	}
	s = reopen(t, s)
	task, err = s.GetUpload(ctx, task.ID)
	if err != nil || task.State != "receiving" || task.Offset != 2 {
		t.Fatal("resume offset after restart", task, err)
	}
	task, err = s.AppendUpload(ctx, task.ID, task.Offset, 4, strings.NewReader("cdef"))
	if err != nil || task.Offset != 6 {
		t.Fatal("persist resumed upload chunk", task, err)
	}

	started := make(chan struct{})
	release := make(chan struct{})
	var startedOnce, releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	backend.mu.Lock()
	backend.uploadErr = func(core.UploadRequest) error {
		startedOnce.Do(func() { close(started) })
		<-release
		return nil
	}
	backend.mu.Unlock()
	s = reopen(t, s)
	task, err = s.CompleteUpload(ctx, task.ID)
	if err != nil || task.State == "receiving" {
		t.Fatal("queue completed upload", task, err)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("resumed queued upload did not reach backend")
	}
	pending, err := s.Stat(ctx, "/bucket/resumed.bin")
	if err != nil || pending.Size != 6 || pending.ETag() == "" {
		t.Fatalf("resumed queued file is not visible: entry=%+v err=%v", pending, err)
	}
	children, err := s.ReadDir(ctx, "/bucket")
	if err != nil {
		t.Fatal("list resumed queued file", err)
	}
	found := false
	for _, child := range children {
		if child.Path == pending.Path && child.ETag() == pending.ETag() {
			found = true
		}
	}
	if !found {
		t.Fatal("directory listing omitted resumed queued file")
	}
	reader, opened, err := s.Open(ctx, "/bucket/resumed.bin")
	if err != nil {
		t.Fatal("open resumed queued file", err)
	}
	data, readErr := io.ReadAll(reader)
	closeErr := reader.Close()
	if readErr != nil || closeErr != nil || string(data) != "abcdef" || opened.ETag() != pending.ETag() {
		t.Fatalf("read resumed queued file: data=%q entry=%+v readErr=%v closeErr=%v", data, opened, readErr, closeErr)
	}
	unblock()
	waitForUploadState(t, s, task.ID, "published")
	published, err := s.Stat(ctx, "/bucket/resumed.bin")
	if err != nil || published.ETag() != pending.ETag() {
		t.Fatalf("resumed publication changed ETag: pending=%q published=%q err=%v", pending.ETag(), published.ETag(), err)
	}
	if got := get(t, s, "/bucket/resumed.bin"); got != "abcdef" {
		t.Fatalf("resumed payload %q", got)
	}
}
func TestPrematureCompletePreservesResumableSession(t *testing.T) {
	s, _ := newTestStore(t)
	ctx := context.Background()
	task, err := s.BeginUpload(ctx, "/bucket/premature.bin", core.WriteOptions{ExpectedLength: 4})
	if err != nil {
		t.Fatal("begin upload", err)
	}
	task, err = s.AppendUpload(ctx, task.ID, 0, 2, strings.NewReader("ab"))
	if err != nil || task.Offset != 2 {
		t.Fatal("append first chunk", task, err)
	}
	if _, err = s.CompleteUpload(ctx, task.ID); !errors.Is(err, core.ErrPrecondition) {
		t.Fatal("incomplete completion", err)
	}
	task, err = s.GetUpload(ctx, task.ID)
	if err != nil || task.State != "receiving" || task.Offset != 2 {
		t.Fatal("session lost after incomplete completion", task, err)
	}
	task, err = s.AppendUpload(ctx, task.ID, task.Offset, 2, strings.NewReader("cd"))
	if err != nil || task.Offset != 4 {
		t.Fatal("resume after incomplete completion", task, err)
	}
	if _, err = s.CompleteUpload(ctx, task.ID); err != nil {
		t.Fatal("complete resumed upload", err)
	}
	waitForUploadState(t, s, task.ID, "published")
	if got := get(t, s, "/bucket/premature.bin"); got != "abcd" {
		t.Fatalf("resumed payload %q", got)
	}
}

func TestUnpublishedWriteProtectsDeleteAndReplace(t *testing.T) {
	s, _ := newTestStore(t)
	put(t, s, "/bucket/queued.bin", "old")
	put(t, s, "/bucket/source.bin", "source")
	id, err := newID()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixNano()
	if _, err = s.db.Exec(`INSERT INTO jobs(id,kind,path,state,created,updated,spool) VALUES(?,'write','/bucket/queued.bin','queued',?,?,?)`, id, now, now, filepath.Join(s.cfg.DataDir, "temp", id+".raw")); err != nil {
		t.Fatal(err)
	}
	if err = s.Remove(context.Background(), "/bucket/queued.bin"); !errors.Is(err, core.ErrConflict) {
		t.Fatal("unpublished write path was deleted", err)
	}
	if _, err = s.Copy(context.Background(), "/bucket/source.bin", "/bucket/queued.bin", true, false); !errors.Is(err, core.ErrConflict) {
		t.Fatal("unpublished write path was replaced", err)
	}
}

func TestTerminalWriteJobsDoNotBlockPathReuse(t *testing.T) {
	s, _ := newTestStore(t)
	insertJob := func(p, state string) {
		t.Helper()
		id, err := newID()
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now().UnixNano()
		if _, err = s.db.Exec(`INSERT INTO jobs(id,kind,path,state,created,updated,spool) VALUES(?,'write',?,?,?,?,?)`, id, p, state, now, now, filepath.Join(s.cfg.DataDir, "temp", id+".raw")); err != nil {
			t.Fatal(err)
		}
	}

	put(t, s, "/bucket/retry.bin", "old")
	insertJob("/bucket/retry.bin", "failed")
	put(t, s, "/bucket/retry.bin", "retried")
	if got := get(t, s, "/bucket/retry.bin"); got != "retried" {
		t.Fatalf("failed job blocked replacement: got %q", got)
	}

	put(t, s, "/bucket/delete.bin", "old")
	insertJob("/bucket/delete.bin", "conflict")
	if err := s.Remove(context.Background(), "/bucket/delete.bin"); err != nil {
		t.Fatalf("conflict job blocked delete: %v", err)
	}

	put(t, s, "/bucket/source.bin", "copy")
	insertJob("/bucket/copy.bin", "failed")
	if _, err := s.Copy(context.Background(), "/bucket/source.bin", "/bucket/copy.bin", true, false); err != nil {
		t.Fatalf("failed job blocked copy: %v", err)
	}

	put(t, s, "/bucket/move-source.bin", "move")
	insertJob("/bucket/move.bin", "conflict")
	if _, err := s.Move(context.Background(), "/bucket/move-source.bin", "/bucket/move.bin", true); err != nil {
		t.Fatalf("conflict job blocked move: %v", err)
	}

	insertJob("/bucket/uncertain.bin", "uncertain")
	if _, err := s.BeginWrite(context.Background(), "/bucket/uncertain.bin", core.WriteOptions{ExpectedLength: -1}); !errors.Is(err, core.ErrConflict) {
		t.Fatalf("uncertain job did not protect path from replacement: %v", err)
	}
	if err := s.Remove(context.Background(), "/bucket/uncertain.bin"); !errors.Is(err, core.ErrConflict) {
		t.Fatalf("uncertain job did not protect path from delete: %v", err)
	}
}

func TestCompleteAndDeleteRaceIsSerialized(t *testing.T) {
	s, _ := newTestStore(t)
	put(t, s, "/bucket/race.bin", "old")
	old, err := s.Stat(context.Background(), "/bucket/race.bin")
	if err != nil {
		t.Fatal("stat existing file", err)
	}
	task, err := s.BeginUpload(context.Background(), "/bucket/race.bin", core.WriteOptions{
		ExpectedLength: 4,
		ExpectedID:     &old.ID,
		ExpectedVersion: &old.Version,
	})
	if err != nil {
		t.Fatal("begin upload", err)
	}
	if _, err = s.AppendUpload(context.Background(), task.ID, 0, 4, strings.NewReader("new!")); err != nil {
		t.Fatal("append upload", err)
	}
	start := make(chan struct{})
	completeErr := make(chan error, 1)
	removeErr := make(chan error, 1)
	go func() {
		<-start
		_, completeErrValue := s.CompleteUpload(context.Background(), task.ID)
		completeErr <- completeErrValue
	}()
	go func() {
		<-start
		removeErr <- s.Remove(context.Background(), "/bucket/race.bin")
	}()
	close(start)
	if err = <-completeErr; err != nil {
		t.Fatal("complete upload during delete race", err)
	}
	deleteResult := <-removeErr
	if deleteResult != nil && !errors.Is(deleteResult, core.ErrConflict) {
		t.Fatal("delete failed during upload race", deleteResult)
	}
	waitForUploadState(t, s, task.ID, "published")
	entry, statErr := s.Stat(context.Background(), "/bucket/race.bin")
	if deleteResult == nil {
		if !errors.Is(statErr, core.ErrNotFound) {
			t.Fatalf("deleted upload path remains: entry=%+v err=%v", entry, statErr)
		}
	} else if statErr != nil || get(t, s, "/bucket/race.bin") != "new!" {
		t.Fatalf("conflicted delete lost published file: entry=%+v err=%v", entry, statErr)
	}
}

func TestCommitAsyncDetachesAfterCompleteInput(t *testing.T) {
	s, _ := newTestStore(t)
	requestCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w, err := s.BeginQueuedWrite(requestCtx, "/bucket/disconnected.bin", core.WriteOptions{ExpectedLength: int64(len("complete body"))})
	if err != nil {
		t.Fatal("begin write", err)
	}
	if _, err = io.WriteString(w, "complete body"); err != nil {
		t.Fatal("write complete body", err)
	}
	cancel()
	_, id, err := w.CommitAsync(requestCtx)
	if err != nil || !validUploadID(id) {
		t.Fatal("request cancellation discarded complete durable input", id, err)
	}
	waitForUploadState(t, s, id, "published")
}

func TestExpiredUploadCannotComplete(t *testing.T) {
	s, _ := newTestStore(t)
	ctx := context.Background()
	task, err := s.BeginUpload(ctx, "/bucket/expired.bin", core.WriteOptions{ExpectedLength: 1})
	if err != nil {
		t.Fatal("begin upload", err)
	}
	if _, err = s.db.Exec("UPDATE upload_sessions SET expires=0 WHERE job=?", task.ID); err != nil {
		t.Fatal("expire upload", err)
	}
	if _, err = s.CompleteUpload(ctx, task.ID); !errors.Is(err, core.ErrNotFound) {
		t.Fatal("expired upload was queued", err)
	}
}

func waitForUploadState(t *testing.T, s *Store, id, want string) core.UploadTask {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		task, err := s.GetUpload(context.Background(), id)
		if err != nil {
			t.Fatal("read upload task", err)
		}
		if task.State == want {
			return task
		}
		if task.State == "uncertain" || task.State == "failed" || task.State == "conflict" || task.State == "aborted" {
			t.Fatalf("upload entered terminal state %q", task.State)
		}
		select {
		case <-deadline:
			t.Fatalf("upload state remained %q, want %q", task.State, want)
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func TestSegmentedReadAndAlbumMembership(t *testing.T) {
	s, b := newTestStore(t)
	ctx := context.Background()
	root, _ := s.Stat(ctx, "/")
	b.mu.Lock()
	b.beforeCreate = func(remote core.RemoteObject) {
		var durable bool
		err := s.db.QueryRow("SELECT EXISTS(SELECT 1 FROM jobs w JOIN objects o ON o.id=w.object JOIN jobs a ON a.object=o.id WHERE w.kind='write' AND w.state='uploaded' AND a.kind='album' AND a.state='creating' AND a.remote=? AND o.remote LIKE 'group:%' AND json_array_length(o.parts,'$.parts')=3 AND NOT EXISTS(SELECT 1 FROM json_each(o.parts,'$.parts') p WHERE json_extract(p.value,'$.uploadState')<>'confirmed'))", remote.ID).Scan(&durable)
		if err != nil || !durable {
			t.Errorf("album RPC preceded durable part receipts: %v", err)
		}
	}
	b.mu.Unlock()
	put(t, s, "/bucket/file", "abcdefghijkl")
	b.mu.Lock()
	b.beforeCreate = nil
	b.mu.Unlock()
	after, _ := s.Stat(ctx, "/")
	if root.ETag() == after.ETag() {
		t.Fatal("ancestor ETag unchanged")
	}
	o := objectAt(t, s, "/bucket/file")
	if len(o.manifest.Parts) != 3 || len(b.albums) != 1 || len(b.albums[0].objects) != 1 || len(b.attachments) != 1 || len(b.attachments[0].objects) != 2 {
		t.Fatal("first album omitted segments")
	}
	var local string
	if err := s.db.QueryRow("SELECT remote FROM objects WHERE id=?", o.id).Scan(&local); err != nil || !strings.HasPrefix(local, "group:") {
		t.Fatal(local, err)
	}
	r, _, err := s.Open(ctx, "/bucket/file")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if _, err = r.Seek(3, io.SeekStart); err != nil || len(b.opens) != 0 {
		t.Fatal("Open/Seek performed I/O", err)
	}
	out, err := io.ReadAll(r)
	if err != nil || string(out) != "defghijkl" || len(b.opens) != 3 || b.opens[0].offset != 11 || b.opens[0].length != 1 || b.opens[1].length != 4 {
		t.Fatal(string(out), b.opens, err)
	}
	if _, err = r.Seek(-2, io.SeekEnd); err != nil {
		t.Fatal(err)
	}
	out, err = io.ReadAll(r)
	if err != nil || string(out) != "kl" {
		t.Fatal(string(out), err)
	}
	if _, err = r.Seek(math.MaxInt64, io.SeekEnd); !errors.Is(err, core.ErrInvalid) {
		t.Fatal(err)
	}
	before := len(b.opens)
	source, err := s.PrepareDownload(ctx, "/bucket/file")
	if err != nil || len(source.Segments) != 3 || source.Segments[2].Offset != 8 || source.Segments[1].Size != 4 || len(b.opens) != before {
		t.Fatal(source, err)
	}
	if err = s.Mkdir(ctx, "/copy"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Copy(ctx, "/bucket/file", "/copy/file", false, false); err != nil {
		t.Fatal(err)
	}
	copied := objectAt(t, s, "/copy/file")
	if copied.id != o.id || get(t, s, "/bucket/file") != "abcdefghijkl" {
		t.Fatal("copy must share immutable group")
	}
	for _, album := range []string{"album-bucket", "album-copy"} {
		for _, state := range copied.manifest.AlbumStates[album] {
			if state != "attached" {
				t.Fatal(copied.manifest)
			}
		}
	}
	if len(copied.manifest.AlbumStates) != 2 {
		t.Fatal("cross-album receipts overwrote primary", copied.manifest)
	}
	put(t, s, "/bucket/empty", "")
	before = len(b.opens)
	if get(t, s, "/bucket/empty") != "" || len(b.opens) != before {
		t.Fatal("empty read contacted backend")
	}
	emptySpool(t, s)
	cfg := s.cfg
	cfg.UploadPolicy = nil
	if _, err := Open(ctx, cfg); !errors.Is(err, core.ErrInvalid) {
		t.Fatal("missing policy accepted", err)
	}
	if _, err := s.BeginWrite(ctx, "/bucket/huge", core.WriteOptions{ExpectedLength: math.MaxInt64}); err != nil {
		t.Fatal("unlimited int64 admission", err)
	}
}

func TestCarrierKindMetadata(t *testing.T) {
	s, _ := newTestStore(t)
	const path = "/bucket/kind"
	put(t, s, path, "abcde")
	o := objectAt(t, s, path)
	check := func(want string) {
		entry, err := s.Stat(context.Background(), path)
		if err != nil || entry.CarrierKind != want {
			t.Fatalf("Stat carrier kind %q, want %q: %v", entry.CarrierKind, want, err)
		}
		reader, entry, err := s.Open(context.Background(), path)
		if err != nil || entry.CarrierKind != want {
			t.Fatalf("Open carrier kind %q, want %q: %v", entry.CarrierKind, want, err)
		}
		if err = reader.Close(); err != nil {
			t.Fatal(err)
		}
		source, err := s.PrepareDownload(context.Background(), path)
		if err != nil || source.Entry.CarrierKind != want {
			t.Fatalf("PrepareDownload carrier kind %q, want %q: %v", source.Entry.CarrierKind, want, err)
		}
	}
	check("bmp")
	// Change only plan.kind: neither the logical content type nor policy snapshot
	// determines the HTTP carrier behavior.
	for i := range o.manifest.Parts {
		o.manifest.Parts[i].Plan.Kind = "mp4"
	}
	if err := saveManifest(context.Background(), s.db, o); err != nil {
		t.Fatal(err)
	}
	check("mp4")
	o.manifest.Parts[1].Plan.Kind = "bmp"
	if err := saveManifest(context.Background(), s.db, o); err != nil {
		t.Fatal(err)
	}
	check("")
}

func TestPrepareDownloadBoundedWorkers(t *testing.T) {
	s, b := newTestStore(t)
	put(t, s, "/bucket/prepared", "abcdefghijklmnopqrst") // Five four-byte parts.
	o := objectAt(t, s, "/bucket/prepared")
	indices := map[string]int{}
	for i, p := range o.manifest.Parts {
		indices[p.Remote.ID] = i
	}
	leaseHeld := func() bool { s.stateMu.Lock(); defer s.stateMu.Unlock(); return s.leases[o.id] > 0 }
	type result struct {
		source core.DownloadSource
		err    error
	}
	waitIndex := func(ch <-chan int) int {
		t.Helper()
		select {
		case index := <-ch:
			return index
		case <-time.After(5 * time.Second):
			t.Fatal("URL worker did not progress")
			return -1
		}
	}
	waitResult := func(ch <-chan result) result {
		t.Helper()
		select {
		case r := <-ch:
			return r
		case <-time.After(5 * time.Second):
			t.Fatal("URL preparation did not drain")
			return result{}
		}
	}
	var mu sync.Mutex
	active, maximum := 0, 0
	enter := func() {
		if !leaseHeld() {
			t.Error("group unpinned during URL preparation")
		}
		mu.Lock()
		active++
		maximum = max(maximum, active)
		mu.Unlock()
	}
	leave := func() {
		if !leaseHeld() {
			t.Error("group unpinned before worker exit")
		}
		mu.Lock()
		active--
		mu.Unlock()
	}
	started, finished := make(chan int, 5), make(chan int, 5)
	release := make([]chan struct{}, 5)
	for i := range release {
		release[i] = make(chan struct{})
	}
	defer func() {
		for _, ch := range release {
			select {
			case <-ch:
			default:
				close(ch)
			}
		}
	}()
	b.mu.Lock()
	b.prepareURL = func(_ context.Context, r core.RemoteObject) (string, error) {
		index := indices[r.ID]
		enter()
		defer leave()
		started <- index
		<-release[index]
		finished <- index
		return "https://lh3.googleusercontent.com/" + r.ID, nil
	}
	b.mu.Unlock()
	done := make(chan result, 1)
	go func() {
		source, err := s.PrepareDownload(context.Background(), "/bucket/prepared")
		done <- result{source, err}
	}()
	firstFour := make([]int, 4)
	for i := range firstFour {
		firstFour[i] = waitIndex(started)
	}
	mu.Lock()
	peak := maximum
	mu.Unlock()
	if peak != 4 {
		t.Fatal("expected exactly four active URL workers", peak)
	}
	select {
	case index := <-started:
		t.Fatal("unbounded fifth worker", index)
	default:
	}
	// Deliberately finish the initial requests in reverse dispatch order.
	for i := len(firstFour) - 1; i >= 0; i-- {
		close(release[firstFour[i]])
		if got := waitIndex(finished); got != firstFour[i] {
			t.Fatal("unexpected completion", got)
		}
	}
	last := waitIndex(started)
	close(release[last])
	waitIndex(finished)
	prepared := waitResult(done)
	if prepared.err != nil || len(prepared.source.Segments) != 5 {
		t.Fatal(prepared.err)
	}
	for i, segment := range prepared.source.Segments {
		if segment.Offset != int64(i*4) || segment.Size != 4 || segment.URL != "https://lh3.googleusercontent.com/"+o.manifest.Parts[i].Remote.ID {
			t.Fatal("segments lost logical ordering", i)
		}
	}
	mu.Lock()
	count := active
	mu.Unlock()
	if count != 0 || leaseHeld() || len(b.opens) != 0 {
		t.Fatal("preparation leaked workers/pins or read file bytes", count)
	}

	// One safe Google error cancels only sibling work. Hold canceled transports
	// open to prove PrepareDownload waits before returning or releasing its pin.
	started, canceled := make(chan int, 5), make(chan int, 4)
	trigger, drain := make(chan struct{}), make(chan struct{})
	defer func() {
		select {
		case <-trigger:
		default:
			close(trigger)
		}
		select {
		case <-drain:
		default:
			close(drain)
		}
	}()
	outer, outerCancel := context.WithCancel(context.Background())
	defer outerCancel()
	b.mu.Lock()
	b.prepareURL = func(ctx context.Context, r core.RemoteObject) (string, error) {
		index := indices[r.ID]
		enter()
		defer leave()
		started <- index
		if index == 0 {
			<-trigger
			return "", &core.RemoteError{Operation: "download", Stage: "http_response", UpstreamStatus: 502, Reason: "rejected", Cause: errors.New("private provider URL")}
		}
		<-ctx.Done()
		canceled <- index
		<-drain
		return "", ctx.Err()
	}
	b.mu.Unlock()
	done = make(chan result, 1)
	go func() { source, err := s.PrepareDownload(outer, "/bucket/prepared"); done <- result{source, err} }()
	for range 4 {
		waitIndex(started)
	}
	close(trigger)
	for range 3 {
		waitIndex(canceled)
	}
	if outer.Err() != nil || !leaseHeld() {
		t.Fatal("child cancellation affected the caller or released its group pin")
	}
	select {
	case <-done:
		t.Fatal("returned before canceled workers drained")
	default:
	}
	select {
	case index := <-started:
		t.Fatal("dispatched work after failure", index)
	default:
	}
	close(drain)
	failed := waitResult(done)
	var diagnostic *core.RemoteError
	if !errors.As(failed.err, &diagnostic) || diagnostic.Operation != "download" || diagnostic.UpstreamStatus != 502 || errors.Is(failed.err, context.Canceled) || strings.Contains(failed.err.Error(), "private") || len(failed.source.Segments) != 0 {
		t.Fatal("first safe diagnostic was replaced or leaked provider detail", failed.err)
	}
	mu.Lock()
	count, peak = active, maximum
	mu.Unlock()
	if count != 0 || peak > 4 || leaseHeld() || outer.Err() != nil {
		t.Fatal("failed preparation did not drain safely", count, peak)
	}
	outerCancel()
	if _, err := s.PrepareDownload(outer, "/bucket/prepared"); !errors.Is(err, context.Canceled) {
		t.Fatal("caller cancellation was not preserved", err)
	}
}

func TestAtomicFailureCancellationAndNoReplay(t *testing.T) {
	s, b := newTestStore(t)
	ctx := context.Background()
	old := put(t, s, "/bucket/file", "old!")
	casOld := put(t, s, "/bucket/cas", "base")
	w := writer(t, s, old.Path, "abcdefghijkl")
	b.mu.Lock()
	b.uploadErr = func(r core.UploadRequest) error {
		if strings.HasSuffix(r.OperationID, ".1") {
			return errors.Join(core.ErrUncertain, errors.New("private provider text"))
		}
		return nil
	}
	b.mu.Unlock()
	if _, err := w.Commit(ctx); !errors.Is(err, core.ErrUncertain) || strings.Contains(err.Error(), "private") {
		t.Fatal(err)
	}
	if get(t, s, old.Path) != "old!" {
		t.Fatal("partial write replaced old file")
	}
	j, err := s.intent(ctx, w.(*writeSession).id)
	if err != nil {
		t.Fatal(err)
	}
	o, err := s.object(ctx, j.object.Int64)
	if err != nil {
		t.Fatal(err)
	}
	if j.state != "uncertain" || o.manifest.Parts[0].UploadState != "confirmed" || o.manifest.Parts[1].UploadState != "uncertain" {
		t.Fatal(j.state, o.manifest)
	}
	b.mu.Lock()
	b.uploadErr = nil
	b.mu.Unlock()
	c, cancel := context.WithCancel(ctx)
	cancelled := writer(t, s, "/bucket/cancelled", "zzzz")
	b.mu.Lock()
	b.afterUpload = func(core.RemoteObject) { cancel() }
	b.mu.Unlock()
	if _, err = cancelled.Commit(c); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	cj, err := s.intent(ctx, cancelled.(*writeSession).id)
	if err != nil {
		t.Fatal(err)
	}
	co, err := s.object(ctx, cj.object.Int64)
	if err != nil || co.manifest.Parts[0].UploadState != "confirmed" {
		t.Fatal("cancel discarded successful receipt", co, err)
	}
	b.mu.Lock()
	b.afterUpload = nil
	count := len(b.uploads)
	b.mu.Unlock()
	if err = s.collect(ctx); err != nil || len(b.trashes) != 0 {
		t.Fatal("unknown upload failed to protect its account", err)
	}
	// Simulate interruption before the unknown-result bookkeeping itself.
	o.manifest.Parts[1].UploadState = "uploading"
	if err = saveManifest(ctx, s.db, o); err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.Exec("UPDATE jobs SET state='uploading' WHERE id=?", j.id); err != nil {
		t.Fatal(err)
	}
	s = reopen(t, s)
	if len(b.uploads) != count || get(t, s, old.Path) != "old!" {
		t.Fatal("uncertain upload replayed or canceled write published")
	}
	cas := writer(t, s, casOld.Path, "CAS!")
	// Model a concurrent namespace version change without bypassing the path guard.
	if _, err := s.db.Exec("UPDATE entries SET version=version+1 WHERE id=?", casOld.ID); err != nil {
		t.Fatal("advance namespace version", err)
	}
	if _, err := cas.Commit(ctx); !errors.Is(err, core.ErrConflict) || get(t, s, casOld.Path) != "base" {
		t.Fatal("CAS replaced a newer namespace version", err)
	}
	emptySpool(t, s)
}

// Seed the exact durable boundary of a server interruption, not a failure that
// has already terminated the write. No large files or live network are used.
func TestRestartResumesConfirmedSnapshot(t *testing.T) {
	s, b := newTestStore(t)
	ctx := context.Background()
	id, err := newID()
	if err != nil {
		t.Fatal(err)
	}
	spool := filepath.Join(s.cfg.DataDir, "temp", id+".raw")
	if err = os.WriteFile(spool, []byte("abcdefghijkl"), 0600); err != nil {
		t.Fatal(err)
	}
	pol, _ := policy(ctx)
	plans, _ := s.cfg.Packer.Plan(12, pol)
	m := core.PartsManifest{Version: 1, LogicalSize: 12, Policy: pol}
	for _, p := range plans {
		m.Parts = append(m.Parts, core.ObjectPart{Plan: p, UploadState: "queued"})
	}
	dst, _ := s.partPath(id, 0)
	carrier, err := s.cfg.Packer.PackPart(ctx, spool, dst, plans[0])
	if err != nil {
		t.Fatal(err)
	}
	remote, err := b.Upload(ctx, core.UploadRequest{Carrier: carrier, Album: core.AlbumRef{AccountID: "account-a"}})
	if err != nil {
		t.Fatal(err)
	}
	m.Parts[0].Carrier, m.Parts[0].Remote, m.Parts[0].UploadState = carrier, remote, "confirmed"
	m.Parts[1].UploadState = "packing"
	dst, _ = s.partPath(id, 1)
	if _, err = s.cfg.Packer.PackPart(ctx, spool, dst, plans[1]); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(dst+".packing", []byte("interrupted"), 0600); err != nil {
		t.Fatal(err)
	}
	raw, _ := manifestJSON(m)
	res, err := s.db.Exec("INSERT INTO objects(account,remote,dedup,sha1,size,format,off,length,unused_at,state,parts) VALUES('account-a',?,'','',12,'parts-v1',0,12,0,'staging',?)", "group:"+id, raw)
	if err != nil {
		t.Fatal(err)
	}
	oid, _ := res.LastInsertId()
	_, err = s.db.Exec("INSERT INTO jobs(id,kind,path,state,created,updated,spool,account,object,length) VALUES(?,'write','/bucket/recovered','uploading',1,1,?,'account-a',?,12)", id, spool, oid)
	if err != nil {
		t.Fatal(err)
	}
	s.cfg.UploadPolicy = func(context.Context) (core.UploadPolicy, error) {
		t.Error("recovery read new settings")
		return core.UploadPolicy{}, core.ErrInvalid
	}
	s = reopen(t, s)
	if len(b.uploads) != 3 || len(b.albums) != 1 || get(t, s, "/bucket/recovered") != "abcdefghijkl" {
		t.Fatal("recovery replayed confirmed part or omitted remainder")
	}
	if o := objectAt(t, s, "/bucket/recovered"); o.manifest.Policy != pol {
		t.Fatal("policy snapshot changed")
	}
	emptySpool(t, s)
}

func TestUnknownAlbumMutationNeverReplays(t *testing.T) {
	for _, create := range []bool{false, true} {
		t.Run(fmt.Sprint("create-", create), func(t *testing.T) {
			s, b := newTestStore(t)
			ctx := context.Background()
			b.mu.Lock()
			if create {
				b.createErr = context.DeadlineExceeded
			} else {
				b.attachErr = core.ErrUncertain
			}
			b.mu.Unlock()
			if _, err := writer(t, s, "/bucket/file", "abcdefghijkl").Commit(ctx); !errors.Is(err, core.ErrUncertain) {
				t.Fatal(err)
			}
			if _, err := s.Stat(ctx, "/bucket/file"); !errors.Is(err, core.ErrNotFound) {
				t.Fatal("unconfirmed album published", err)
			}
			attachments := len(b.attachments)
			s = reopen(t, s)
			if len(b.uploads) != 3 || len(b.albums) != 1 || len(b.attachments) != attachments {
				t.Fatal("unknown album mutation replayed")
			}
			if err := s.collect(ctx); err != nil || len(b.trashes) != 0 {
				t.Fatal("uncertain membership lost protection", err)
			}
		})
	}
	s, b := newTestStore(t)
	ctx := context.Background()
	put(t, s, "/bucket/source", "abcdefghijkl")
	if err := s.Mkdir(ctx, "/uncertain"); err != nil {
		t.Fatal(err)
	}
	b.mu.Lock()
	b.attachErr = core.ErrUncertain
	b.mu.Unlock()
	if _, err := s.Copy(ctx, "/bucket/source", "/uncertain/file", false, false); !errors.Is(err, core.ErrUncertain) {
		t.Fatal(err)
	}
	before := len(b.attachments)
	s = reopen(t, s)
	if get(t, s, "/bucket/source") != "abcdefghijkl" || len(b.attachments) != before {
		t.Fatal("copy corrupted primary membership or replayed")
	}
	o := objectAt(t, s, "/bucket/source")
	for _, state := range o.manifest.AlbumStates["album-bucket"] {
		if state != "attached" {
			t.Fatal("copy overwrote primary receipts")
		}
	}
	if _, err := s.Stat(ctx, "/uncertain/file"); !errors.Is(err, core.ErrNotFound) {
		t.Fatal("unknown copy published", err)
	}
	if err := s.Remove(ctx, "/bucket/source"); err != nil {
		t.Fatal(err)
	}
	if err := s.collect(ctx); err != nil || len(b.trashes) != 0 {
		t.Fatal("copy receipt did not protect group", err)
	}
}

func TestConfirmedAlbumBindingRecovery(t *testing.T) {
	s, b := newTestStore(t)
	ctx := context.Background()
	if _, err := s.db.Exec("CREATE TEMP TRIGGER fail_album_bind BEFORE UPDATE OF album ON buckets BEGIN SELECT RAISE(FAIL,'private database detail'); END"); err != nil {
		t.Fatal(err)
	}
	if _, err := writer(t, s, "/bucket/file", "abcdefghijkl").Commit(ctx); !errors.Is(err, core.ErrUncertain) || strings.Contains(err.Error(), "private") {
		t.Fatal(err)
	}
	var state string
	if err := s.db.QueryRow("SELECT state FROM jobs WHERE kind='write'").Scan(&state); err != nil || state != "uploaded" {
		t.Fatal("confirmed receipt not recoverable", state, err)
	}
	if err := s.collect(ctx); err != nil || len(b.trashes) != 0 {
		t.Fatal("known receipt lost protection", err)
	}
	if _, err := s.db.Exec("DROP TRIGGER fail_album_bind"); err != nil {
		t.Fatal(err)
	}
	s = reopen(t, s)
	if len(b.uploads) != 3 || len(b.albums) != 1 || len(b.attachments) != 1 || len(b.attachments[0].objects) != 2 || get(t, s, "/bucket/file") != "abcdefghijkl" {
		t.Fatal("confirmed create replayed or remainder omitted")
	}
	emptySpool(t, s)
}

func TestPhysicalDedupReadLeasesAndFairGC(t *testing.T) {
	s, b := newTestStore(t)
	ctx := context.Background()
	put(t, s, "/bucket/one", "abcdabcd")
	put(t, s, "/bucket/two", "abcdabcd")
	if _, err := s.Copy(ctx, "/bucket/one", "/bucket/copy", false, false); err != nil {
		t.Fatal(err)
	}
	r, _, err := s.Open(ctx, "/bucket/one")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	for _, p := range []string{"/bucket/one", "/bucket/two"} {
		if err = s.Remove(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	if err = s.collect(ctx); err != nil || len(b.trashes) != 0 {
		t.Fatal("trashed shared reference", err)
	}
	if err = s.Remove(ctx, "/bucket/copy"); err != nil {
		t.Fatal(err)
	}
	if err = s.collect(ctx); err != nil || len(b.trashes) != 0 {
		t.Fatal("trashed read lease", err)
	}
	data, err := io.ReadAll(r)
	if err != nil || string(data) != "abcdabcd" {
		t.Fatal(string(data), err)
	}
	if err = s.collect(ctx); err != nil || len(b.trashes) != 0 {
		t.Fatal("EOF released lease", err)
	}
	if err = r.Close(); err != nil {
		t.Fatal(err)
	}
	if err = s.collect(ctx); err != nil || len(b.trashes) != 1 || len(b.data) != 0 {
		t.Fatal("physical domain not reclaimed exactly once", b.trashes, err)
	}
	var count int
	if err = s.db.QueryRow("SELECT count(*) FROM objects").Scan(&count); err != nil || count != 0 {
		t.Fatal("reclaimed groups retained", count, err)
	}
	put(t, s, "/bucket/fail", "111")
	s.cfg.Accounts.Select(ctx, "account-b")
	if err = s.Mkdir(ctx, "/other"); err != nil {
		t.Fatal(err)
	}
	put(t, s, "/other/pass", "222")
	for _, p := range []string{"/bucket/fail", "/other/pass"} {
		if err = s.Remove(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	// NULL album uncertainty is not account-wide upload uncertainty.
	_, err = s.db.Exec("INSERT INTO jobs(id,kind,path,state,created,updated,account) VALUES('empty-album','album','','uncertain',1,1,'account-b')")
	if err != nil {
		t.Fatal(err)
	}
	b.mu.Lock()
	b.trashErr["account-a"] = errors.New("known rejection")
	b.mu.Unlock()
	if err = s.collect(ctx); err == nil {
		t.Fatal("expected first domain rejection")
	}
	if err = s.db.QueryRow("SELECT count(*) FROM objects WHERE account='account-b'").Scan(&count); err != nil || count != 0 {
		t.Fatal("failed account starved another domain", count, err)
	}
}

// Model optional provider metadata on independently published groups without
// creating invalid carriers or relying on the store's domain matcher in fake GC.
func gcAliases(t *testing.T, s *Store, b *fakeBackend, targets []int, keys []string) []objectRecord {
	t.Helper()
	var objects []objectRecord
	for i := range targets {
		p := fmt.Sprintf("/bucket/alias-%d", i)
		put(t, s, p, "same")
		objects = append(objects, objectAt(t, s, p))
	}
	remotes := make([]core.RemoteObject, len(objects))
	for i, target := range targets {
		remotes[i] = objects[target].manifest.Parts[0].Remote
		remotes[i].DedupKey = keys[i]
	}
	s.mutationMu.Lock()
	defer s.mutationMu.Unlock()
	for i := range objects {
		objects[i].manifest.Parts[0].Remote = remotes[i]
		if err := saveManifest(context.Background(), s.db, objects[i]); err != nil {
			t.Fatal(err)
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	data := map[string][]byte{}
	for _, r := range remotes {
		data[r.ID] = b.data[r.ID]
	}
	b.data, b.uploads = data, remotes
	return objects
}

func TestGCMediaIDAliases(t *testing.T) {
	ctx := context.Background()
	for _, keys := range [][]string{{"key", ""}, {"", "key"}} {
		t.Run(fmt.Sprintf("optional-key-%q", keys[0]), func(t *testing.T) {
			s, b := newTestStore(t)
			objects := gcAliases(t, s, b, []int{0, 0}, keys)
			if err := s.Remove(ctx, "/bucket/alias-0"); err != nil {
				t.Fatal(err)
			}
			if err := s.collect(ctx); err != nil || len(b.trashes) != 0 {
				t.Fatal("same-ID reference ignored optional key", b.trashes, err)
			}
			r, _, err := s.Open(ctx, "/bucket/alias-1")
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			if err = s.Remove(ctx, "/bucket/alias-1"); err != nil {
				t.Fatal(err)
			}
			if err = s.collect(ctx); err != nil || len(b.trashes) != 0 {
				t.Fatal("same-ID read lease ignored", err)
			}
			if err = r.Close(); err != nil {
				t.Fatal(err)
			}
			if _, err = s.db.Exec("INSERT INTO jobs(id,kind,path,state,created,updated,account,object) VALUES('alias-receipt','album','','uncertain',1,1,'account-a',?)", objects[1].id); err != nil {
				t.Fatal(err)
			}
			if err = s.collect(ctx); err != nil || len(b.trashes) != 0 {
				t.Fatal("same-ID job protection lost", err)
			}
			if _, err = s.db.Exec("UPDATE jobs SET state='published' WHERE id='alias-receipt'"); err != nil {
				t.Fatal(err)
			}
			if err = s.collect(ctx); err != nil || len(b.trashes) != 1 {
				t.Fatal("unlinked aliases not reclaimed once", b.trashes, err)
			}
			if b.trashes[0].ID != objects[0].manifest.Parts[0].Remote.ID || b.trashes[0].DedupKey != "key" {
				t.Fatal("wrong physical delete descriptor", b.trashes)
			}
			if err = s.collect(ctx); err != nil || len(b.trashes) != 1 {
				t.Fatal("alias receipt replayed", err)
			}
		})
	}
	for _, fixture := range []struct {
		name    string
		targets []int
		keys    []string
	}{
		{"same-ID-conflicting-keys", []int{0, 0}, []string{"key-a", "key-b"}},
		{"dedup-linked-ID-conflicting-keys", []int{0, 1, 1}, []string{"key-a", "key-a", "key-b"}},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			s, b := newTestStore(t)
			objects := gcAliases(t, s, b, fixture.targets, fixture.keys)
			for i := 0; i < len(objects)-1; i++ {
				if err := s.Remove(ctx, fmt.Sprintf("/bucket/alias-%d", i)); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.collect(ctx); err != nil && !errors.Is(err, core.ErrConflict) {
				t.Fatal(err)
			}
			if len(b.trashes) != 0 {
				t.Fatal("conflicting alias reference was deleted")
			}
			if err := s.Remove(ctx, fmt.Sprintf("/bucket/alias-%d", len(objects)-1)); err != nil {
				t.Fatal(err)
			}
			if err := s.collect(ctx); !errors.Is(err, core.ErrConflict) || len(b.trashes) != 0 {
				t.Fatal("conflicting keys were treated as one confirmed deletion", err)
			}
			for _, before := range objects {
				o, err := s.object(ctx, before.id)
				if err != nil || o.manifest.Parts[0].TrashState != "" {
					t.Fatal("conflicting receipt falsely reclaimed", o, err)
				}
			}
		})
	}
	t.Run("dedup-linked-ID-with-keyless-alias", func(t *testing.T) {
		s, b := newTestStore(t)
		objects := gcAliases(t, s, b, []int{0, 0, 2, 2}, []string{"", "key", "key", ""})
		for i := 0; i < 3; i++ {
			if err := s.Remove(ctx, fmt.Sprintf("/bucket/alias-%d", i)); err != nil {
				t.Fatal(err)
			}
		}
		if err := s.collect(ctx); err != nil || len(b.trashes) != 0 {
			t.Fatal("keyless alias of dedup-linked ID lost its reference", err)
		}
		r, _, err := s.Open(ctx, "/bucket/alias-3")
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		if err = s.Remove(ctx, "/bucket/alias-3"); err != nil {
			t.Fatal(err)
		}
		if err = s.collect(ctx); err != nil || len(b.trashes) != 0 {
			t.Fatal("dedup-linked alias read lease lost", err)
		}
		if err = r.Close(); err != nil {
			t.Fatal(err)
		}
		// Inspect durable per-part receipts before collect prunes fully reclaimed groups.
		func() {
			s.mutationMu.Lock()
			defer s.mutationMu.Unlock()
			claim, err := s.claimDeletion(ctx, domainOf(objects[0].manifest.Parts[0].Remote))
			if err != nil || claim == nil {
				t.Fatal(claim, err)
			}
			if claim.remote.ID != objects[0].manifest.Parts[0].Remote.ID || claim.remote.DedupKey != "key" {
				t.Fatal("dispatch chose an arbitrary keyless alias", claim.remote)
			}
			if err = b.Trash(ctx, claim.remote); err != nil {
				t.Fatal(err)
			}
			if err = s.finishDeletion(claim, nil); err != nil {
				t.Fatal(err)
			}
			var id, key, state string
			if err = s.db.QueryRow("SELECT remote,remote_dedup,state FROM jobs WHERE id=?", claim.job).Scan(&id, &key, &state); err != nil || id != claim.remote.ID || key != "key" || state != "published" {
				t.Fatal("physical receipt disagrees with dispatch", id, key, state, err)
			}
			for _, before := range objects {
				o, err := s.object(ctx, before.id)
				if err != nil || o.manifest.Parts[0].TrashState != "trashed" {
					t.Fatal("SQL and Go receipt matching disagree", o, err)
				}
			}
		}()
		if err = s.collect(ctx); err != nil || len(b.trashes) != 1 || len(b.data) != 0 {
			t.Fatal("known aliases were not deleted exactly once", b.trashes, err)
		}
	})
	t.Run("definite-failure-attempted-once", func(t *testing.T) {
		s, b := newTestStore(t)
		gcAliases(t, s, b, []int{0, 0, 2, 2}, []string{"", "key", "key", ""})
		for i := 0; i < 4; i++ {
			if err := s.Remove(ctx, fmt.Sprintf("/bucket/alias-%d", i)); err != nil {
				t.Fatal(err)
			}
		}
		b.mu.Lock()
		b.trashErr["account-a"] = errors.New("known rejection")
		b.mu.Unlock()
		if err := s.collect(ctx); err == nil || len(b.trashes) != 1 {
			t.Fatal("aliases retried the same physical deletion in one pass", b.trashes, err)
		}
	})
}

type blockedBody struct {
	started, closed chan struct{}
	once            sync.Once
	closes          int
	mu              sync.Mutex
}

func (r *blockedBody) Read([]byte) (int, error) {
	close(r.started)
	<-r.closed
	return 0, errors.New("private URL")
}
func (r *blockedBody) Close() error {
	r.once.Do(func() { r.mu.Lock(); r.closes++; r.mu.Unlock(); close(r.closed) })
	return nil
}
func TestStreamingCancellationAndInterruptedTrash(t *testing.T) {
	s, b := newTestStore(t)
	ctx := context.Background()
	put(t, s, "/bucket/file", "abcd")
	body := &blockedBody{started: make(chan struct{}), closed: make(chan struct{})}
	b.mu.Lock()
	b.openRange = func(context.Context, core.RemoteObject, int64, int64) (io.ReadCloser, error) { return body, nil }
	b.mu.Unlock()
	r, _, err := s.Open(ctx, "/bucket/file")
	if err != nil {
		t.Fatal(err)
	}
	read := make(chan error, 1)
	go func() { _, err := r.Read(make([]byte, 1)); read <- err }()
	select {
	case <-body.started:
	case <-time.After(5 * time.Second):
		t.Fatal("read did not start")
	}
	closed := make(chan error, 1)
	go func() { closed <- r.Close() }()
	select {
	case err := <-read:
		if !errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "private") {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not cancel body")
	}
	if err = <-closed; err != nil {
		t.Fatal(err)
	}
	body.mu.Lock()
	closes := body.closes
	body.mu.Unlock()
	if closes != 1 {
		t.Fatal(closes)
	}
	o := objectAt(t, s, "/bucket/file")
	if err = s.Remove(ctx, "/bucket/file"); err != nil {
		t.Fatal(err)
	}
	s.mutationMu.Lock()
	claim, err := s.claimDeletion(ctx, domainOf(o.manifest.Parts[0].Remote))
	s.mutationMu.Unlock()
	if err != nil || claim == nil {
		t.Fatal(claim, err)
	}
	s = reopen(t, s)
	if err = s.collect(ctx); err != nil || len(b.trashes) != 0 {
		t.Fatal("interrupted trash replayed", err)
	}
	o, err = s.object(ctx, o.id)
	if err != nil || o.manifest.Parts[0].TrashState != "uncertain" {
		t.Fatal(o, err)
	}
}

type overlapPacker struct {
	fakePacker
	mu       sync.Mutex
	inFlight int
	peak     int
}

func (p *overlapPacker) PackPart(ctx context.Context, src, dst string, plan core.PartPlan) (core.Carrier, error) {
	p.mu.Lock()
	p.inFlight++
	if p.inFlight > p.peak {
		p.peak = p.inFlight
	}
	p.mu.Unlock()
	time.Sleep(3 * time.Millisecond)
	c, err := p.fakePacker.PackPart(ctx, src, dst, plan)
	p.mu.Lock()
	p.inFlight--
	p.mu.Unlock()
	return c, err
}

func TestParallelPartUploadOverlapsAndJournalsReceipts(t *testing.T) {
	s, b := newTestStore(t)
	op := &overlapPacker{}
	s.cfg.Packer = op
	payload := "0123456789abcdefghijklmnopqrstuvwxyz" // 9 fake parts across 3 batches
	put(t, s, "/bucket/parallel", payload)
	op.mu.Lock()
	peak := op.peak
	op.mu.Unlock()
	if peak < 2 {
		t.Fatalf("packing did not overlap: peak=%d", peak)
	}
	o := objectAt(t, s, "/bucket/parallel")
	seen := map[string]bool{}
	for i, part := range o.manifest.Parts {
		if part.UploadState != "confirmed" || part.Remote.ID == "" || seen[part.Remote.ID] {
			t.Fatalf("part %d receipt not confirmed uniquely: %+v", i, part)
		}
		seen[part.Remote.ID] = true
	}
	b.mu.Lock()
	uploads := len(b.uploads)
	b.mu.Unlock()
	if uploads != len(o.manifest.Parts) || get(t, s, "/bucket/parallel") != payload {
		t.Fatalf("payload or upload count mismatch: uploads=%d parts=%d", uploads, len(o.manifest.Parts))
	}
}

func TestParallelPartUploadJournalsSiblingSuccessOnFailure(t *testing.T) {
	s, b := newTestStore(t)
	ctx := context.Background()
	w := writer(t, s, "/bucket/partial-parallel", "abcdefghijklmnop") // 4 parts -> first batch of 3
	b.mu.Lock()
	b.uploadErr = func(r core.UploadRequest) error {
		if strings.HasSuffix(r.OperationID, ".1") {
			return errors.Join(core.ErrUncertain, errors.New("provider uncertain"))
		}
		return nil
	}
	b.mu.Unlock()
	if _, err := w.Commit(ctx); !errors.Is(err, core.ErrUncertain) {
		t.Fatalf("expected uncertain error, got %v", err)
	}
	j, err := s.intent(ctx, w.(*writeSession).id)
	if err != nil {
		t.Fatal(err)
	}
	o, err := s.object(ctx, j.object.Int64)
	if err != nil {
		t.Fatal(err)
	}
	if o.manifest.Parts[1].UploadState != "uncertain" {
		t.Fatalf("failed part must be uncertain, got %s", o.manifest.Parts[1].UploadState)
	}
	// Every sibling that completed Upload successfully must have its receipt journaled.
	siblingOK := o.manifest.Parts[0].UploadState == "confirmed" && o.manifest.Parts[2].UploadState == "confirmed"
	if !siblingOK {
		t.Fatalf("sibling receipts lost: parts=%+v", o.manifest.Parts)
	}
}
