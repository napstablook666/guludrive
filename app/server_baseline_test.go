package app

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/xml"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"guludrive/core"
)

// BenchmarkGoDAVBaseline exercises the Go HTTP handler over a deterministic,
// in-memory fixture. It does not open a user data directory or cloud account.
func BenchmarkGoDAVBaseline(b *testing.B) {
	const files = 10000
	const payloadSize = 2 << 20
	const rangeSize = 1 << 20

	fs := &smokeFS{files: make(map[string]smokeFile, files+2), nextID: files + 2}
	payload := bytes.Repeat([]byte{0x5a}, payloadSize)
	fs.files["/"] = smokeFile{entry: coreEntry("/", "", true)}
	fs.files["/fixture"] = smokeFile{entry: coreEntry("/fixture", "fixture", true)}
	for i := 0; i < files; i++ {
		name := fmt.Sprintf("/fixture/item-%05d.bin", i)
		fs.files[name] = smokeFile{
			entry: core.Entry{ID: int64(i + 3), Path: name, Name: fmt.Sprintf("item-%05d.bin", i), Size: payloadSize},
			data:  payload,
		}
	}

	server, err := newTestServer(b, Config{DataDir: b.TempDir(), MaxFileSize: payloadSize}, fs, smokeAccounts{}, nil)
	if err != nil {
		b.Fatal(err)
	}
	defer server.Close(context.Background())
	httpServer := httptest.NewServer(server.Handler())
	defer httpServer.Close()
	client := httpServer.Client()
	client.Timeout = 30 * time.Second

	b.ReportAllocs()
	b.Run("propfind-10000-complete-xml", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			req, err := http.NewRequest("PROPFIND", httpServer.URL+"/dav/fixture/", nil)
			if err != nil {
				b.Fatal(err)
			}
			req.SetBasicAuth("admin", "test-password")
			req.Header.Set("Depth", "1")
			res, err := client.Do(req)
			if err != nil {
				b.Fatal(err)
			}
			if res.StatusCode != http.StatusMultiStatus {
				res.Body.Close()
				b.Fatalf("PROPFIND status %d", res.StatusCode)
			}

			hrefs := make(map[string]struct{}, files+1)
			decoder := xml.NewDecoder(res.Body)
			for {
				token, err := decoder.Token()
				if err == io.EOF {
					break
				}
				if err != nil {
					res.Body.Close()
					b.Fatalf("decode PROPFIND XML: %v", err)
				}
				start, ok := token.(xml.StartElement)
				if !ok || start.Name.Local != "href" {
					continue
				}
				var href string
				if err := decoder.DecodeElement(&href, &start); err != nil {
					res.Body.Close()
					b.Fatalf("read href: %v", err)
				}
				if _, exists := hrefs[href]; exists {
					res.Body.Close()
					b.Fatalf("duplicate href %q", href)
				}
				hrefs[href] = struct{}{}
			}
			if err := res.Body.Close(); err != nil {
				b.Fatalf("close PROPFIND response: %v", err)
			}
			if len(hrefs) != files+1 {
				b.Fatalf("PROPFIND returned %d unique entries, want %d", len(hrefs), files+1)
			}
		}
	})

	b.Run("propfind-10000-complete-xml-samples", func(b *testing.B) {
		samples, writer := openDAVPerfSamples(b)
		if samples != nil {
			defer samples.Close()
		}
		for i := 0; i < b.N; i++ {
			req, err := http.NewRequest("PROPFIND", httpServer.URL+"/dav/fixture/", nil)
			if err != nil {
				b.Fatal(err)
			}
			req.SetBasicAuth("admin", "test-password")
			req.Header.Set("Depth", "1")
			started := time.Now()
			res, err := client.Do(req)
			if err != nil {
				b.Fatal(err)
			}
			body, readErr := io.ReadAll(res.Body)
			closeErr := res.Body.Close()
			if readErr != nil {
				b.Fatalf("read PROPFIND response: %v", readErr)
			}
			if closeErr != nil {
				b.Fatalf("close PROPFIND response: %v", closeErr)
			}
			elapsed := time.Since(started)
			if res.StatusCode != http.StatusMultiStatus {
				b.Fatalf("PROPFIND status %d", res.StatusCode)
			}
			entries := countDAVResponses(b, body)
			if entries != files+1 {
				b.Fatalf("PROPFIND returned %d entries, want %d", entries, files+1)
			}
			b.ReportMetric(float64(elapsed.Nanoseconds()), "request-ns/op")
			if writer != nil {
				if err := writer.Write([]string{"go", strconv.Itoa(i), strconv.FormatInt(elapsed.Nanoseconds(), 10), strconv.Itoa(len(body)), strconv.Itoa(entries), strconv.Itoa(res.StatusCode)}); err != nil {
					b.Fatalf("write DAV performance sample: %v", err)
				}
			}
		}
		if writer != nil {
			writer.Flush()
			if err := writer.Error(); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("random-range-1m-first-byte", func(b *testing.B) {
		rng := rand.New(rand.NewSource(0x47554c55))
		samples, writer := openBaselineSamples(b, "random-read")
		if samples != nil {
			defer samples.Close()
		}
		b.SetBytes(rangeSize)
		for i := 0; i < b.N; i++ {
			start := rng.Intn(payloadSize - rangeSize + 1)
			name := fmt.Sprintf("random-read-%05d", i)
			filePath := fmt.Sprintf("/dav/fixture/item-%05d.bin", i%files)
			req, err := http.NewRequest(http.MethodGet, httpServer.URL+filePath, nil)
			if err != nil {
				b.Fatal(err)
			}
			req.SetBasicAuth("admin", "test-password")
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, start+rangeSize-1))
			began := time.Now()
			res, err := client.Do(req)
			if err != nil {
				b.Fatal(err)
			}
			if res.StatusCode != http.StatusPartialContent {
				res.Body.Close()
				b.Fatalf("range status %d", res.StatusCode)
			}
			if _, err := io.ReadFull(res.Body, make([]byte, 1)); err != nil {
				res.Body.Close()
				b.Fatalf("read first byte: %v", err)
			}
			firstByte := time.Since(began)
			b.ReportMetric(float64(firstByte.Nanoseconds()), "first-byte-ns/op")
			bodyBegan := time.Now()
			n, err := io.Copy(io.Discard, res.Body)
			closeErr := res.Body.Close()
			if err != nil {
				b.Fatalf("read range body: %v", err)
			}
			if n != rangeSize-1 {
				b.Fatalf("read %d range bytes after first byte, want %d", n, rangeSize-1)
			}
			if closeErr != nil {
				b.Fatalf("close range response: %v", closeErr)
			}
			if writer != nil {
				if err := writer.Write([]string{
					name, strconv.Itoa(i), filePath, strconv.Itoa(start),
					strconv.FormatInt(firstByte.Nanoseconds(), 10),
					strconv.FormatInt(time.Since(bodyBegan).Nanoseconds(), 10),
					strconv.Itoa(rangeSize), "206",
				}); err != nil {
					b.Fatalf("write raw read sample: %v", err)
				}
			}
		}
		if writer != nil {
			writer.Flush()
			if err := writer.Error(); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func countDAVResponses(b *testing.B, body []byte) int {
	b.Helper()
	decoder := xml.NewDecoder(bytes.NewReader(body))
	entries := 0
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			return entries
		}
		if err != nil {
			b.Fatalf("decode DAV response XML: %v", err)
		}
		if start, ok := token.(xml.StartElement); ok && start.Name.Local == "response" {
			entries++
		}
	}
}

func openDAVPerfSamples(b *testing.B) (*os.File, *csv.Writer) {
	b.Helper()
	path := os.Getenv("GULUDRIVE_DAV_PERF_RAW")
	if path == "" {
		return nil, nil
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		b.Fatalf("open DAV performance samples: %v", err)
	}
	writer := csv.NewWriter(file)
	if err := writer.Write([]string{"implementation", "iteration", "elapsed_ns", "response_bytes", "entries", "status"}); err != nil {
		_ = file.Close()
		b.Fatalf("write DAV performance header: %v", err)
	}
	return file, writer
}

func openBaselineSamples(b *testing.B, name string) (*os.File, *csv.Writer) {
	b.Helper()
	path := os.Getenv("GULUDRIVE_BASELINE_RAW")
	if path == "" {
		return nil, nil
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		b.Fatalf("open raw baseline samples: %v", err)
	}
	writer := csv.NewWriter(file)
	info, err := file.Stat()
	if err != nil {
		file.Close()
		b.Fatalf("stat raw baseline samples: %v", err)
	}
	if info.Size() == 0 {
		if err := writer.Write([]string{"sample", "iteration", "path", "range_start", "first_byte_ns", "remaining_body_ns", "bytes", "status"}); err != nil {
			file.Close()
			b.Fatalf("write raw baseline header: %v", err)
		}
	}
	return file, writer
}

// TestGoDAVBaselineEdgeCases keeps protocol behavior in the baseline contract.
func TestGoDAVBaselineEdgeCases(t *testing.T) {
	fs := &smokeFS{files: map[string]smokeFile{
		"/":               {entry: coreEntry("/", "", true)},
		"/fixture":        {entry: coreEntry("/fixture", "fixture", true)},
		"/fixture/中文.txt": {entry: core.Entry{ID: 3, Path: "/fixture/中文.txt", Name: "中文.txt", Size: 3}, data: []byte("old")},
	}, nextID: 4}
	s, err := newTestServer(t, Config{DataDir: t.TempDir(), MaxFileSize: 1024}, fs, smokeAccounts{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(context.Background())
	h := httptest.NewServer(s.Handler())
	defer h.Close()
	request := func(method, path string, body io.Reader) *http.Response {
		r, err := http.NewRequest(method, h.URL+path, body)
		if err != nil {
			t.Fatal(err)
		}
		r.SetBasicAuth("admin", "test-password")
		res, err := h.Client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	res := request(http.MethodGet, "/dav/fixture/%E4%B8%AD%E6%96%87.txt", nil)
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("unicode path status %d", res.StatusCode)
	}
	res = request(http.MethodPut, "/dav/fixture/%E4%B8%AD%E6%96%87.txt", strings.NewReader("replacement"))
	res.Body.Close()
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("overwrite status %d", res.StatusCode)
	}
	res = request(http.MethodGet, "/dav/fixture/%E4%B8%AD%E6%96%87.txt", nil)
	data, err := io.ReadAll(res.Body)
	res.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "replacement" {
		t.Fatalf("overwrite payload %q", data)
	}
	res = request(http.MethodGet, "/dav/fixture/%E4%B8%AD%E6%96%87.txt", nil)
	res.Body.Close()
	if got := res.Header.Get("Content-Length"); got != strconv.Itoa(len("replacement")) {
		t.Fatalf("length %s", got)
	}
}

func coreEntry(path, name string, dir bool) core.Entry {
	entry := core.Entry{ID: 1, Path: path, Name: name, IsDir: dir}
	if !dir {
		entry.Size = 2 << 20
	}
	return entry
}
