package command

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// RunRust starts the Actions-built Rust service and, when requested, opens the
// native client against the same loopback endpoint. The service is the sole
// writer for the selected data directory; the Go application is not started.
func RunRust(args []string, version string, openUI func(context.Context, string) error) error {
	for _, arg := range args {
		switch arg {
		case "-h", "--help", "-help":
			printRustHelp()
			return nil
		case "-version", "--version":
			fmt.Fprintln(os.Stdout, version)
			return nil
		default:
			return errors.New("invalid flags; use guludrive -help")
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	binary, err := rustBinary()
	if err != nil {
		return err
	}
	listen := os.Getenv("GULUDRIVE_LISTEN")
	if listen == "" {
		listen = "127.0.0.1:8787"
	}
	base, err := rustBaseURL(listen)
	if err != nil {
		return err
	}
	token, err := readinessToken()
	if err != nil {
		return fmt.Errorf("create Rust readiness token: %w", err)
	}

	cmd := exec.Command(binary)
	cmd.Stdout, cmd.Stderr, cmd.Stdin = os.Stdout, os.Stderr, os.Stdin
	cmd.Env = setEnv(os.Environ(), "GULUDRIVE_LISTEN", listen)
	cmd.Env = setEnv(cmd.Env, "GULUDRIVE_READY_TOKEN", token)
	// Leave GULUDRIVE_DATA_DIR untouched when unset. The Rust service then uses
	// its executable directory, matching the legacy privateRoot contract.
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start Rust service %q: %w", binary, err)
	}
	process := &rustProcess{done: make(chan struct{})}
	go process.wait(cmd)
	defer stopRust(cmd, process)

	if err := waitRustReady(ctx, base+"/api/status", token, process.done); err != nil {
		return err
	}
	if openUI == nil {
		select {
		case <-ctx.Done():
			return nil
		case <-process.done:
			return process.exitError("Rust service exited while running")
		}
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	uiDone := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		uiDone <- openUI(runCtx, base)
	}()
	select {
	case err := <-uiDone:
		return err
	case <-process.done:
		return process.exitError("Rust service exited while the UI was running")
	case <-ctx.Done():
		return nil
	}
}

type rustProcess struct {
	done chan struct{}
	mu   sync.Mutex
	err  error
}

func (p *rustProcess) wait(cmd *exec.Cmd) {
	err := cmd.Wait()
	p.mu.Lock()
	p.err = err
	p.mu.Unlock()
	close(p.done)
}

func (p *rustProcess) exitError(prefix string) error {
	p.mu.Lock()
	err := p.err
	p.mu.Unlock()
	if exitErr, ok := err.(*exec.ExitError); ok {
		return fmt.Errorf("%s (exit code %d): %w", prefix, exitErr.ExitCode(), err)
	}
	if err != nil {
		return fmt.Errorf("%s: %w", prefix, err)
	}
	return errors.New(prefix + " (exit code 0)")
}

func stopRust(cmd *exec.Cmd, process *rustProcess) {
	select {
	case <-process.done:
		return
	default:
	}
	if cmd.Process == nil {
		return
	}
	_ = cmd.Process.Signal(os.Interrupt)
	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	select {
	case <-process.done:
	case <-timer.C:
		_ = cmd.Process.Kill()
		<-process.done
	}
}

func waitRust(ctx context.Context, url string) error {
	return waitRustReady(ctx, url, "", nil)
}

func waitRustReady(ctx context.Context, url, token string, done <-chan struct{}) error {
	client := &http.Client{Timeout: 500 * time.Millisecond}
	deadline := time.NewTimer(15 * time.Second)
	defer deadline.Stop()
	for {
		if done != nil {
			select {
			case <-done:
				return errors.New("Rust service exited before becoming ready")
			default:
			}
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err == nil && token != "" {
			request.Header.Set("X-GuluDrive-Ready", token)
		}
		var resp *http.Response
		if err == nil {
			resp, err = client.Do(request)
		}
		if err == nil {
			var probe struct {
				ReadyToken string `json:"readyToken"`
			}
			if resp.StatusCode == http.StatusOK {
				_ = json.NewDecoder(io.LimitReader(resp.Body, 16<<10)).Decode(&probe)
			}
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK && (token == "" || probe.ReadyToken == token) {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return errors.New("Rust service did not become ready")
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func rustBinary() (string, error) {
	if binary := os.Getenv("GULUDRIVE_SERVICE_BIN"); binary != "" {
		if info, err := os.Stat(binary); err == nil && !info.IsDir() {
			return binary, nil
		}
		return "", fmt.Errorf("Rust service executable not found at %q", binary)
	}
	executable, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("find Rust service executable: %w", err)
	}
	executable, err = filepath.EvalSymlinks(executable)
	if err != nil {
		return "", fmt.Errorf("resolve GuluDrive executable: %w", err)
	}
	extension := ""
	if runtime.GOOS == "windows" {
		extension = ".exe"
	}
	candidates := make([]string, 0, 2)
	if target := rustTarget(); target != "" {
		candidates = append(candidates, filepath.Join(filepath.Dir(executable), "guludrive-service-"+target+extension))
	}
	candidates = append(candidates, filepath.Join(filepath.Dir(executable), "guludrive-service"+extension))
	for _, candidate := range candidates {
		if info, statErr := os.Stat(candidate); statErr == nil && !info.IsDir() {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("Rust service executable not found; searched %s", strings.Join(candidates, ", "))
}
func rustTarget() string {
	return rustTargetFor(runtime.GOOS, runtime.GOARCH)
}

func rustTargetFor(goos, goarch string) string {
	if goarch != "amd64" && goarch != "arm64" {
		return ""
	}
	if goos != "windows" && goos != "linux" && goos != "darwin" {
		return ""
	}
	return goos + "-" + goarch
}

func rustBaseURL(listen string) (string, error) {
	host, port, err := net.SplitHostPort(listen)
	if err != nil || port == "" {
		return "", fmt.Errorf("invalid GULUDRIVE_LISTEN %q; expected host:port", listen)
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port), nil
}

func readinessToken() (string, error) {
	value := make([]byte, 32)
	if _, err := rand.Read(value); err != nil {
		return "", err
	}
	return hex.EncodeToString(value), nil
}

func setEnv(env []string, key, value string) []string {
	prefix := key + "="
	result := make([]string, 0, len(env)+1)
	found := false
	for _, item := range env {
		if strings.HasPrefix(item, prefix) {
			if !found {
				result = append(result, prefix+value)
				found = true
			}
			continue
		}
		result = append(result, item)
	}
	if !found {
		result = append(result, prefix+value)
	}
	return result
}

func printRustHelp() {
	fmt.Fprintln(os.Stdout, "GuluDrive\nUsage: guludrive [-help] [-version]\n\nStarts the Rust Web/API/WebDAV service. Set GULUDRIVE_LISTEN to choose the address.\nSet GULUDRIVE_SERVICE_BIN to override the sidecar path.")
}
