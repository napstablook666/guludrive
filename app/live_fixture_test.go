package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"

	"guludrive/core"
)

// TestLiveFixtureServer runs the production HTTP handler against a temporary
// in-memory filesystem. GitHub Actions uses it as the emulator's local service;
// it never contacts Google Photos or a user account.
func TestLiveFixtureServer(t *testing.T) {
	if os.Getenv("GULUDRIVE_LIVE_FIXTURE") != "true" {
		t.Skip("runner-only GulUDrive fixture is disabled")
	}
	mediaPath := os.Getenv("GULUDRIVE_FIXTURE_MEDIA")
	if mediaPath == "" {
		t.Fatal("GULUDRIVE_FIXTURE_MEDIA is required")
	}
	media, err := os.ReadFile(mediaPath)
	if err != nil {
		t.Fatalf("read runner media: %v", err)
	}
	if len(media) == 0 {
		t.Fatal("runner media is empty")
	}

	now := time.Now().UTC()
	fs := &smokeFS{
		files: map[string]smokeFile{
			"/": {entry: core.Entry{ID: 1, Path: "/", Name: "/", IsDir: true, Version: 1, ModTime: now}},
			"/bucket": {entry: core.Entry{ID: 2, Path: "/bucket", Name: "bucket", IsDir: true, Version: 1, ModTime: now}},
			"/bucket/range.mp4": {entry: core.Entry{
				ID: 3, Path: "/bucket/range.mp4", Name: "range.mp4", Size: int64(len(media)), Version: 1,
				ModTime: now, ContentType: "video/mp4", CarrierKind: "bmp",
			}, data: media},
			"/bucket/sequential.mp4": {entry: core.Entry{
				ID: 4, Path: "/bucket/sequential.mp4", Name: "sequential.mp4", Size: int64(len(media)), Version: 1,
				ModTime: now, ContentType: "video/mp4", CarrierKind: "mp4",
			}, data: media},
		},
		buckets: []core.Bucket{{
			ID: 2, Name: "bucket", Album: core.AlbumRef{ID: "fixture-album", AccountID: "fixture-account"}, CreatedAt: now,
		}},
		nextID: 5,
	}

	service, err := newTestServer(t, Config{DataDir: t.TempDir(), MaxFileSize: int64(len(media)) + 1}, fs, smokeAccounts{}, nil)
	if err != nil {
		t.Fatalf("start production GulUDrive handler: %v", err)
	}

	tracePath := os.Getenv("GULUDRIVE_FIXTURE_TRACE")
	if tracePath != "" {
		if err := os.MkdirAll(filepath.Dir(tracePath), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(tracePath, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var traceMu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		recorder := &liveFixtureResponseWriter{ResponseWriter: w}
		service.Handler().ServeHTTP(recorder, r)
		if tracePath == "" {
			return
		}
		record := map[string]any{
			"method":        r.Method,
			"path":          r.URL.RequestURI(),
			"range":         r.Header.Get("Range"),
			"ifRange":       r.Header.Get("If-Range"),
			"authenticated": r.Header.Get("Cookie") != "",
			"status":        recorder.statusCode(),
		}
		encoded, _ := json.Marshal(record)
		traceMu.Lock()
		defer traceMu.Unlock()
		file, openErr := os.OpenFile(tracePath, os.O_WRONLY|os.O_APPEND, 0o600)
		if openErr == nil {
			_, _ = file.Write(append(encoded, '\n'))
			_ = file.Close()
		}
	}))
	t.Cleanup(func() {
		server.Close()
		_ = service.Close(context.Background())
	})

	urlFile := os.Getenv("GULUDRIVE_FIXTURE_URL_FILE")
	if urlFile == "" {
		t.Fatal("GULUDRIVE_FIXTURE_URL_FILE is required")
	}
	if err := os.MkdirAll(filepath.Dir(urlFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(urlFile, []byte(server.URL+"\n"), 0o600); err != nil {
		t.Fatalf("publish fixture URL: %v", err)
	}
	t.Logf("runner-local GulUDrive fixture listening at %s", server.URL)

	stopping := make(chan os.Signal, 1)
	signal.Notify(stopping, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(stopping)
	<-stopping
}

type liveFixtureResponseWriter struct {
	http.ResponseWriter
	status int
}

func (w *liveFixtureResponseWriter) WriteHeader(code int) {
	if w.status != 0 {
		return
	}
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

func (w *liveFixtureResponseWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(p)
}

func (w *liveFixtureResponseWriter) statusCode() int {
	if w.status == 0 {
		return http.StatusOK
	}
	return w.status
}
