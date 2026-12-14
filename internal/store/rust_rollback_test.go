package store

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"

	"guludrive/core"
	"guludrive/internal/database"
)

type rollbackAccounts struct {
	id string
}

func (a rollbackAccounts) Accounts(ctx context.Context) ([]core.Account, error) {
	return []core.Account{{ID: a.id, Selected: true}}, ctx.Err()
}

func (rollbackAccounts) Login(context.Context, string) (core.Account, error) {
	return core.Account{}, core.ErrUnsupported
}

func (rollbackAccounts) Select(context.Context, string) error { return core.ErrUnsupported }

func (rollbackAccounts) Remove(context.Context, string) error { return core.ErrUnsupported }

// TestRustWrittenDataReadback opens the data directory produced by the Rust
// protocol smoke and reads it through the legacy Go store. The workflow runs
// this test only after the Rust process has written the same directory.
func TestRustWrittenDataReadback(t *testing.T) {
	dataDir := os.Getenv("GULUDRIVE_ROLLBACK_DATA_DIR")
	carrierDir := os.Getenv("GULUDRIVE_ROLLBACK_CARRIER_DIR")
	if dataDir == "" || carrierDir == "" {
		t.Skip("set GULUDRIVE_ROLLBACK_DATA_DIR and GULUDRIVE_ROLLBACK_CARRIER_DIR")
	}

	carriers := make(map[string][]byte)
	entries, err := os.ReadDir(carrierDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(carrierDir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		carriers[entry.Name()] = data
	}

	db, err := database.Open(context.Background(), dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	backend := &fakeBackend{data: carriers, trashErr: map[string]error{}}
	filesystem, err := Open(context.Background(), Config{
		DB:           db,
		DataDir:      dataDir,
		Backend:      backend,
		Accounts:     rollbackAccounts{id: "0123456789abcdef0123456789abcdef"},
		Packer:       fakePacker{},
		UploadPolicy: policy,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer filesystem.Close()

	for _, test := range []struct {
		path string
		want string
	}{
		{path: "/bucket/fixture.txt", want: "abcdef"},
		{path: "/bucket/uploaded.txt", want: "new-payload-readback"},
		{path: "/bucket/mount-created.txt", want: "mounted-write-readback"},
	} {
		reader, _, err := filesystem.Open(context.Background(), test.path)
		if err != nil {
			t.Fatalf("open %s: %v", test.path, err)
		}
		got, readErr := io.ReadAll(reader)
		closeErr := reader.Close()
		if readErr != nil {
			t.Fatalf("read %s: %v", test.path, readErr)
		}
		if closeErr != nil {
			t.Fatalf("close %s: %v", test.path, closeErr)
		}
		if string(got) != test.want {
			t.Fatalf("readback %s = %q, want %q", test.path, got, test.want)
		}
	}
	session, err := filesystem.BeginWrite(context.Background(), "/bucket/rollback-added.txt", core.WriteOptions{ExpectedLength: int64(len("go-added"))})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(session, "go-added"); err != nil {
		_ = session.Abort()
		t.Fatal(err)
	}
	if _, err := session.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
	reader, _, err := filesystem.Open(context.Background(), "/bucket/rollback-added.txt")
	if err != nil {
		t.Fatal(err)
	}
	got, readErr := io.ReadAll(reader)
	closeErr := reader.Close()
	if readErr != nil {
		t.Fatal(readErr)
	}
	if closeErr != nil {
		t.Fatal(closeErr)
	}
	if string(got) != "go-added" {
		t.Fatalf("rollback-created file = %q, want %q", got, "go-added")
	}
	t.Log("legacy Go store read Rust-written files and read back a file created after rollback")
}
