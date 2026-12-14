package app

import (
	"bytes"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"guludrive/core"
)

const rustLockReadyToken = "go-rust-lock-fixture"

func TestRustServiceLockInteroperability(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("the cross-implementation lock contract is Windows-specific")
	}
	binary := os.Getenv("GULUDRIVE_SERVICE_BIN")
	if binary == "" {
		t.Skip("set GULUDRIVE_SERVICE_BIN to the Rust service binary")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	dataDir := t.TempDir()
	listen := unusedTCPAddress(t)
	rust := startRustLockFixture(t, binary, dataDir, listen)
	rust.waitReady(t, listen)
	if _, contender, err := privateRoot(dataDir); err == nil {
		_ = contender.Close()
		t.Fatal("Go acquired instance.lock while Rust owned the data directory")
	} else if !errors.Is(err, core.ErrBusy) {
		t.Fatalf("Go lock conflict must wrap core.ErrBusy, got %v", err)
	} else {
		t.Logf("Rust -> Go: %v", err)
	}
	rust.stop(t)

	_, goLock, err := privateRoot(dataDir)
	if err != nil {
		t.Fatalf("Go could not acquire the released lock: %v", err)
	}
	lockHeld := true
	defer func() {
		if lockHeld {
			_ = goLock.Close()
		}
	}()
	blocked := startRustLockFixture(t, binary, dataDir, listen)
	select {
	case <-blocked.done:
		if blocked.err == nil {
			t.Fatal("Rust exited successfully while Go owned the data directory")
		}
		var exitErr *exec.ExitError
		if !errors.As(blocked.err, &exitErr) || exitErr.ExitCode() == 0 {
			t.Fatalf("Rust must exit non-zero on a lock conflict, got %v", blocked.err)
		}
		if !strings.Contains(blocked.stderr.String(), "data directory is already in use") {
			t.Fatalf("Rust failed for a reason other than the instance lock: %v; %s", blocked.err, &blocked.stderr)
		}
		t.Logf("Go -> Rust: %v; %s", blocked.err, &blocked.stderr)
	case <-time.After(10 * time.Second):
		blocked.stop(t)
		t.Fatal("Rust remained running while Go owned the data directory")
	}
	if err := goLock.Close(); err != nil {
		t.Fatal(err)
	}
	lockHeld = false
	restarted := startRustLockFixture(t, binary, dataDir, listen)
	restarted.waitReady(t, listen)
}

type rustLockFixture struct {
	command *exec.Cmd
	done    chan struct{}
	err     error
	stderr  bytes.Buffer
}

func startRustLockFixture(t *testing.T, binary, dataDir, listen string) *rustLockFixture {
	t.Helper()
	fixture := &rustLockFixture{command: exec.Command(binary), done: make(chan struct{})}
	env := os.Environ()
	for key, value := range map[string]string{
		"GULUDRIVE_DATA_DIR":    dataDir,
		"GULUDRIVE_LISTEN":      listen,
		"GULUDRIVE_READY_TOKEN": rustLockReadyToken,
	} {
		prefix := key + "="
		filtered := make([]string, 0, len(env)+1)
		for _, item := range env {
			if !strings.HasPrefix(strings.ToUpper(item), prefix) {
				filtered = append(filtered, item)
			}
		}
		env = append(filtered, prefix+value)
	}
	fixture.command.Env = env
	fixture.command.Stdout = io.Discard
	fixture.command.Stderr = &fixture.stderr
	if err := fixture.command.Start(); err != nil {
		t.Fatalf("start Rust service: %v", err)
	}
	go func() {
		fixture.err = fixture.command.Wait()
		close(fixture.done)
	}()
	t.Cleanup(func() { fixture.stop(t) })
	return fixture
}

func (fixture *rustLockFixture) waitReady(t *testing.T, listen string) {
	t.Helper()
	client := &http.Client{Timeout: 300 * time.Millisecond}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-fixture.done:
			t.Fatalf("Rust service exited before readiness: %v; %s", fixture.err, &fixture.stderr)
		default:
		}
		request, err := http.NewRequest(http.MethodGet, "http://"+listen+"/api/status", nil)
		if err == nil {
			request.Header.Set("X-GuluDrive-Ready", rustLockReadyToken)
			response, requestErr := client.Do(request)
			if requestErr == nil {
				response.Body.Close()
				if response.StatusCode == http.StatusOK {
					return
				}
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	fixture.stop(t)
	t.Fatalf("Rust service did not become ready: %s", &fixture.stderr)
}

func (fixture *rustLockFixture) stop(t *testing.T) {
	t.Helper()
	select {
	case <-fixture.done:
		return
	default:
	}
	if err := fixture.command.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		t.Errorf("stop Rust service: %v", err)
	}
	select {
	case <-fixture.done:
	case <-time.After(5 * time.Second):
		t.Error("Rust service did not exit after termination")
	}
}

func unusedTCPAddress(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	return address
}
