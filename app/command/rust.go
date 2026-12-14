package command

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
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
	binary := os.Getenv("GULUDRIVE_SERVICE_BIN")
	if binary == "" {
		binary = "guludrive-service"
	}
	cmd := exec.CommandContext(ctx, binary)
	cmd.Stdout, cmd.Stderr, cmd.Stdin = os.Stdout, os.Stderr, os.Stdin
	cmd.Env = os.Environ()
	if os.Getenv("GULUDRIVE_LISTEN") == "" {
		cmd.Env = append(cmd.Env, "GULUDRIVE_LISTEN=127.0.0.1:8787")
	}
	if os.Getenv("GULUDRIVE_DATA_DIR") == "" {
		cmd.Env = append(cmd.Env, "GULUDRIVE_DATA_DIR=data")
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start Rust service: %w", err)
	}
	defer func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	}()

	base := "http://127.0.0.1:8787"
	if err := waitRust(ctx, base+"/api/status"); err != nil {
		return err
	}
	if openUI == nil {
		<-ctx.Done()
		return nil
	}
	return openUI(ctx, base)
}

func waitRust(ctx context.Context, url string) error {
	client := &http.Client{Timeout: 500 * time.Millisecond}
	deadline := time.NewTimer(15 * time.Second)
	defer deadline.Stop()
	for {
		resp, err := client.Get(url)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode < 500 {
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

func printRustHelp() {
	fmt.Fprintln(os.Stdout, "GuluDrive\nUsage: guludrive [-help] [-version]\n\nStarts the Rust Web/API/WebDAV service on 127.0.0.1:8787.\nSet GULUDRIVE_SERVICE_BIN to the Actions-built service executable.")
}
