package app

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"guludrive/core"
)

// BenchmarkGoDAVBaseline is the repeatable Go reference workload used by CI.
// It deliberately uses the in-memory test filesystem, so no personal cloud data
// or credentials can enter the comparison. The same request shapes are used by
// the Rust implementation's black-box harness.
func BenchmarkGoDAVBaseline(b *testing.B) {
	const files = 10000
	fs := &smokeFS{files: make(map[string]smokeFile, files+2), nextID: files + 2}
	payload := bytes.Repeat([]byte{0x5a}, 2<<20)
	fs.files["/"] = smokeFile{entry: coreEntry("/", "", true)}
	fs.files["/fixture"] = smokeFile{entry: coreEntry("/fixture", "fixture", true)}
	for i := 0; i < files; i++ {
		name := fmt.Sprintf("/fixture/item-%05d.bin", i)
		data := []byte(nil)
		if i == 0 { data = payload }
		fs.files[name] = smokeFile{entry: coreEntry(name, fmt.Sprintf("item-%05d.bin", i), false), data: data}
	}
	server, err := newTestServer(b, Config{DataDir: b.TempDir(), MaxFileSize: 2 << 20}, fs, smokeAccounts{}, nil)
	if err != nil { b.Fatal(err) }
	defer server.Close(context.Background())
	httpServer := httptest.NewServer(server.Handler())
	defer httpServer.Close()
	client := httpServer.Client()
	client.Timeout = 30 * 1000 * 1000 * 1000

	b.ReportAllocs()
	b.Run("propfind-depth-1", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			req, _ := http.NewRequest("PROPFIND", httpServer.URL+"/dav/fixture/", nil)
			req.SetBasicAuth("admin", "test-password")
			req.Header.Set("Depth", "1")
			res, err := client.Do(req); if err != nil { b.Fatal(err) }
			io.Copy(io.Discard, res.Body); res.Body.Close()
			if res.StatusCode != http.StatusMultiStatus { b.Fatalf("PROPFIND status %d", res.StatusCode) }
		}
	})
	b.Run("random-range-1m", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			path := "/dav/fixture/item-" + fmt.Sprintf("%05d", 0) + ".bin"
			req, _ := http.NewRequest(http.MethodGet, httpServer.URL+path, nil)
			req.SetBasicAuth("admin", "test-password")
			req.Header.Set("Range", "bytes=1048576-2097151")
			res, err := client.Do(req); if err != nil { b.Fatal(err) }
			io.Copy(io.Discard, res.Body); res.Body.Close()
			if res.StatusCode != http.StatusPartialContent { b.Fatalf("range status %d", res.StatusCode) }
		}
	})
}

// TestGoDAVBaselineEdgeCases keeps protocol behavior in the baseline contract.
func TestGoDAVBaselineEdgeCases(t *testing.T) {
	fs := &smokeFS{files: map[string]smokeFile{
		"/": {entry: coreEntry("/", "", true)},
		"/fixture": {entry: coreEntry("/fixture", "fixture", true)},
		"/fixture/中文.txt": {entry: coreEntry("/fixture/中文.txt", "中文.txt", false), data: []byte("old")},
	}, nextID: 4}
	s, err := newTestServer(t, Config{DataDir: t.TempDir(), MaxFileSize: 1024}, fs, smokeAccounts{}, nil)
	if err != nil { t.Fatal(err) }
	defer s.Close(context.Background())
	h := httptest.NewServer(s.Handler()); defer h.Close()
	request := func(method, path string, body io.Reader) *http.Response {
		r, _ := http.NewRequest(method, h.URL+path, body); r.SetBasicAuth("admin", "test-password")
		res, err := h.Client().Do(r); if err != nil { t.Fatal(err) }; return res
	}
	res := request(http.MethodGet, "/dav/fixture/%E4%B8%AD%E6%96%87.txt", nil); res.Body.Close()
	if res.StatusCode != http.StatusOK { t.Fatalf("unicode path status %d", res.StatusCode) }
	res = request(http.MethodPut, "/dav/fixture/%E4%B8%AD%E6%96%87.txt", strings.NewReader("replacement")); res.Body.Close()
	if res.StatusCode != http.StatusCreated { t.Fatalf("overwrite status %d", res.StatusCode) }
	res = request(http.MethodGet, "/dav/fixture/%E4%B8%AD%E6%96%87.txt", nil); data, _ := io.ReadAll(res.Body); res.Body.Close()
	if string(data) != "replacement" { t.Fatalf("overwrite payload %q", data) }
	res = request(http.MethodGet, "/dav/fixture/%E4%B8%AD%E6%96%87.txt", nil); res.Body.Close()
	if got := res.Header.Get("Content-Length"); got != strconv.Itoa(len("replacement")) { t.Fatalf("length %s", got) }
}

func coreEntry(path, name string, dir bool) core.Entry {
	return core.Entry{ID: int64(len(path)) + 1, Path: path, Name: name, IsDir: dir, Size: 2 << 20}
}
