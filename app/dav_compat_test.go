package app

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"guludrive/core"
)

func newCompatFixture(t *testing.T, cfg Config, files map[string]smokeFile) (*Server, *smokeFS) {
	t.Helper()
	base := map[string]smokeFile{
		"/":       {entry: core.Entry{ID: 1, Path: "/", IsDir: true, ModTime: time.Unix(1700000000, 0).UTC()}},
		"/bucket": {entry: core.Entry{ID: 2, Path: "/bucket", Name: "bucket", IsDir: true, ModTime: time.Unix(1700000000, 0).UTC()}},
	}
	for p, f := range files {
		base[p] = f
	}
	filesystem := &smokeFS{files: base, nextID: 100}
	s, err := newTestServer(t, cfg, filesystem, smokeAccounts{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	return s, filesystem
}

func TestInlinePreviewAndMP4Range(t *testing.T) {
	payload := []byte("0123456789abcdef")
	mtime := time.Unix(1700000000, 0).UTC()
	s, _ := newCompatFixture(t, Config{}, map[string]smokeFile{
		"/bucket/clip.mp4":  {entry: core.Entry{ID: 3, Path: "/bucket/clip.mp4", Name: "clip.mp4", Size: int64(len(payload)), ModTime: mtime, ContentType: "video/mp4", CarrierKind: "mp4"}, data: payload},
		"/bucket/photo.jpg": {entry: core.Entry{ID: 4, Path: "/bucket/photo.jpg", Name: "photo.jpg", Size: int64(len(payload)), ModTime: mtime, ContentType: "image/jpeg"}, data: payload},
		"/bucket/page.html": {entry: core.Entry{ID: 5, Path: "/bucket/page.html", Name: "page.html", Size: int64(len(payload)), ModTime: mtime, ContentType: "text/html"}, data: payload},
		"/bucket/icon.svg":  {entry: core.Entry{ID: 6, Path: "/bucket/icon.svg", Name: "icon.svg", Size: int64(len(payload)), ModTime: mtime, ContentType: "image/svg+xml"}, data: payload},
	})
	login := administratorRequest(s.Handler(), "POST", "/api/session", `{"username":"admin","password":"test-password"}`, nil)
	if login.Code != http.StatusOK {
		t.Fatalf("login failed: %d", login.Code)
	}
	cookie := login.Result().Cookies()[0]

	send := func(method, target, byteRange string, withSession bool) (*httptest.ResponseRecorder, http.Header) {
		t.Helper()
		r := httptest.NewRequest(method, "http://guludrive.test"+target, nil)
		if withSession {
			r.AddCookie(cookie)
		}
		if byteRange != "" {
			r.Header.Set("Range", byteRange)
		}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w, w.Result().Header
	}

	for _, tc := range []struct {
		name       string
		method     string
		target     string
		byteRange  string
		wantStatus int
		wantBody   string
		wantDisp   string
		wantRange  string
	}{
		{name: "mp4 inline full", method: "GET", target: "/api/file?path=/bucket/clip.mp4&inline=1", wantStatus: 200, wantBody: string(payload), wantDisp: "inline"},
		{name: "mp4 inline byte range", method: "GET", target: "/api/file?path=/bucket/clip.mp4&inline=1", byteRange: "bytes=2-5", wantStatus: 206, wantBody: "2345", wantDisp: "inline", wantRange: "bytes 2-5/16"},
		{name: "mp4 inline suffix range", method: "GET", target: "/api/file?path=/bucket/clip.mp4&inline=1", byteRange: "bytes=-4", wantStatus: 206, wantBody: "cdef", wantDisp: "inline", wantRange: "bytes 12-15/16"},
		{name: "mp4 inline open ended range", method: "GET", target: "/api/file?path=/bucket/clip.mp4&inline=1", byteRange: "bytes=10-", wantStatus: 206, wantBody: "abcdef", wantDisp: "inline", wantRange: "bytes 10-15/16"},
		{name: "mp4 inline head", method: "HEAD", target: "/api/file?path=/bucket/clip.mp4&inline=1", wantStatus: 200, wantBody: "", wantDisp: "inline"},
		{name: "mp4 download stays attachment", method: "GET", target: "/api/file?path=/bucket/clip.mp4", wantStatus: 200, wantBody: string(payload), wantDisp: "attachment"},
		{name: "jpeg inline", method: "GET", target: "/api/file?path=/bucket/photo.jpg&inline=1", wantStatus: 200, wantBody: string(payload), wantDisp: "inline"},
		{name: "html never inline", method: "GET", target: "/api/file?path=/bucket/page.html&inline=1", wantStatus: 200, wantBody: string(payload), wantDisp: "attachment"},
		{name: "svg never inline", method: "GET", target: "/api/file?path=/bucket/icon.svg&inline=1", wantStatus: 200, wantBody: string(payload), wantDisp: "attachment"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, h := send(tc.method, tc.target, tc.byteRange, true)
			if w.Code != tc.wantStatus {
				t.Fatalf("status %d, want %d: %s", w.Code, tc.wantStatus, w.Body.String())
			}
			if !strings.HasPrefix(h.Get("Content-Disposition"), tc.wantDisp) {
				t.Fatalf("Content-Disposition = %q, want prefix %q", h.Get("Content-Disposition"), tc.wantDisp)
			}
			if h.Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(h.Get("Content-Security-Policy"), "sandbox") {
				t.Fatalf("missing isolation headers: %v", h)
			}
			if h.Get("Accept-Ranges") != "bytes" {
				t.Fatalf("Accept-Ranges = %q, want bytes", h.Get("Accept-Ranges"))
			}
			if h.Get("Content-Range") != tc.wantRange {
				t.Fatalf("Content-Range = %q, want %q", h.Get("Content-Range"), tc.wantRange)
			}
			if w.Body.String() != tc.wantBody {
				t.Fatalf("body = %q, want %q", w.Body.String(), tc.wantBody)
			}
		})
	}

	anon, _ := send("GET", "/api/file?path=/bucket/clip.mp4&inline=1", "", false)
	if anon.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated inline preview must be rejected, got %d", anon.Code)
	}
}

func TestWebDAVLockAndDeadProperties(t *testing.T) {
	payload := []byte("0123456789abcdef")
	s, _ := newCompatFixture(t, Config{}, map[string]smokeFile{
		"/bucket/file.bin": {entry: core.Entry{ID: 3, Path: "/bucket/file.bin", Name: "file.bin", Size: int64(len(payload)), ModTime: time.Unix(1700000000, 0).UTC(), ContentType: "application/octet-stream"}, data: payload},
	})

	dav := func(method, target, body string, hdr map[string]string) (int, http.Header, string) {
		t.Helper()
		r := httptest.NewRequest(method, "http://guludrive.test"+target, strings.NewReader(body))
		r.SetBasicAuth("admin", "test-password")
		for k, v := range hdr {
			r.Header.Set(k, v)
		}
		if body != "" && hdr["Content-Type"] == "" {
			r.Header.Set("Content-Type", "application/xml; charset=utf-8")
		}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w.Code, w.Result().Header, w.Body.String()
	}

	const filePath = "/dav/bucket/file.bin"
	setXML := `<?xml version="1.0"?><D:propertyupdate xmlns:D="DAV:" xmlns:se="urn:sync:meta" xmlns:o="urn:other:meta"><D:set><D:prop><se:meta>alpha</se:meta><o:meta>beta</o:meta></D:prop></D:set></D:propertyupdate>`
	code, _, body := dav("PROPPATCH", filePath, setXML, nil)
	if code != http.StatusMultiStatus || !strings.Contains(body, "200 OK") {
		t.Fatalf("PROPPATCH failed: %d %s", code, body)
	}

	findXML := `<?xml version="1.0"?><D:propfind xmlns:D="DAV:" xmlns:se="urn:sync:meta" xmlns:o="urn:other:meta" xmlns:m="urn:missing"><D:prop><se:meta/><o:meta/><m:absent/></D:prop></D:propfind>`
	code, _, body = dav("PROPFIND", filePath, findXML, map[string]string{"Depth": "0"})
	if code != http.StatusMultiStatus || !strings.Contains(body, ">alpha<") || !strings.Contains(body, ">beta<") || !strings.Contains(body, "404 Not Found") {
		t.Fatalf("PROPFIND dead properties mismatch: %d %s", code, body)
	}
	_, _, body = dav("PROPFIND", filePath, `<?xml version="1.0"?><D:propfind xmlns:D="DAV:"><D:allprop/></D:propfind>`, map[string]string{"Depth": "0"})
	if !strings.Contains(body, "alpha") || !strings.Contains(body, "beta") {
		t.Fatalf("allprop omitted dead properties: %s", body)
	}

	lockXML := `<?xml version="1.0"?><D:lockinfo xmlns:D="DAV:"><D:locktype><D:write/></D:locktype><D:lockscope><D:exclusive/></D:lockscope><D:owner>autosync</D:owner></D:lockinfo>`
	code, hdr, _ := dav("LOCK", filePath, lockXML, map[string]string{"Depth": "infinity", "Timeout": "Second-120"})
	if code != http.StatusOK || hdr.Get("Lock-Token") == "" {
		t.Fatalf("LOCK failed: %d %v", code, hdr)
	}
	token := strings.Trim(hdr.Get("Lock-Token"), "<>")
	ifToken := map[string]string{"If": "(<" + token + ">)", "Content-Type": "application/octet-stream"}

	if code, _, _ = dav("LOCK", filePath, lockXML, nil); code != http.StatusLocked {
		t.Fatalf("second exclusive LOCK should be 423, got %d", code)
	}
	if code, _, _ = dav("PUT", filePath, "intruder", map[string]string{"Content-Type": "application/octet-stream"}); code != http.StatusLocked {
		t.Fatalf("PUT without lock token should be 423, got %d", code)
	}
	if code, _, _ = dav("PROPPATCH", filePath, setXML, nil); code != http.StatusLocked {
		t.Fatalf("PROPPATCH without lock token should be 423, got %d", code)
	}
	if code, _, _ = dav("PUT", filePath, "intruder", map[string]string{"If": "(<opaquelocktoken:wrong>)", "Content-Type": "application/octet-stream"}); code != http.StatusPreconditionFailed {
		t.Fatalf("PUT with non-matching lock token should be 412, got %d", code)
	}
	if code, _, _ = dav("PUT", filePath, "updated-content", ifToken); code < 200 || code >= 300 {
		t.Fatalf("PUT with lock token failed: %d", code)
	}
	_, _, body = dav("PROPFIND", filePath, `<?xml version="1.0"?><D:propfind xmlns:D="DAV:"><D:prop><D:lockdiscovery/></D:prop></D:propfind>`, map[string]string{"Depth": "0"})
	if !strings.Contains(body, token) {
		t.Fatalf("lockdiscovery missing active token: %s", body)
	}

	code, _, body = dav("MOVE", filePath, "", map[string]string{"Destination": "/dav/bucket/moved.bin", "If": "(<" + token + ">)"})
	if code < 200 || code >= 300 {
		t.Fatalf("MOVE with lock token failed: %d %s", code, body)
	}
	const movedPath = "/dav/bucket/moved.bin"
	_, _, body = dav("PROPFIND", movedPath, findXML, map[string]string{"Depth": "0"})
	if !strings.Contains(body, ">alpha<") || !strings.Contains(body, ">beta<") {
		t.Fatalf("MOVE lost dead properties: %s", body)
	}
	_, _, body = dav("PROPFIND", movedPath, `<?xml version="1.0"?><D:propfind xmlns:D="DAV:"><D:prop><D:lockdiscovery/></D:prop></D:propfind>`, map[string]string{"Depth": "0"})
	if !strings.Contains(body, token) {
		t.Fatalf("MOVE lost active lock on new path: %s", body)
	}
	if code, _, _ = dav("UNLOCK", movedPath, "", map[string]string{"Lock-Token": "<" + token + ">"}); code != http.StatusNoContent {
		t.Fatalf("UNLOCK failed: %d", code)
	}
	if code, _, _ = dav("PUT", movedPath, "after-unlock", map[string]string{"Content-Type": "application/octet-stream"}); code < 200 || code >= 300 {
		t.Fatalf("PUT after UNLOCK failed: %d", code)
	}
	if code, _, _ = dav("DELETE", movedPath, "", nil); code != http.StatusNoContent {
		t.Fatalf("DELETE failed: %d", code)
	}
	var leftover int
	if err := s.db.QueryRow("SELECT COUNT(*) FROM dav_props WHERE path=?", "/bucket/moved.bin").Scan(&leftover); err != nil || leftover != 0 {
		t.Fatalf("DELETE left dead properties: count=%d err=%v", leftover, err)
	}
}

func TestWebDAVChunkedPUTAndConcurrentSync(t *testing.T) {
	s, _ := newCompatFixture(t, Config{}, nil)
	server := httptest.NewServer(s.Handler())
	t.Cleanup(server.Close)

	// Unknown-length chunked upload (Transfer-Encoding: chunked, ContentLength = -1).
	chunkBody := bytes.Repeat([]byte("abcd"), 32)
	req, err := http.NewRequest("PUT", server.URL+"/dav/bucket/chunked.mp4", io.NopCloser(bytes.NewReader(chunkBody)))
	if err != nil {
		t.Fatal(err)
	}
	req.ContentLength = -1
	req.TransferEncoding = []string{"chunked"}
	req.Header.Set("Content-Type", "video/mp4")
	req.SetBasicAuth("admin", "test-password")
	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("chunked PUT status = %d, want 201", resp.StatusCode)
	}

	// Race 6 concurrent create-only uploads with If-None-Match: *.
	statuses := make(chan int, 6)
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			r, err := http.NewRequest("PUT", server.URL+"/dav/bucket/race.bin", io.NopCloser(strings.NewReader(fmt.Sprintf("writer-%d", n))))
			if err != nil {
				statuses <- -1
				return
			}
			r.ContentLength = -1
			r.Header.Set("If-None-Match", "*")
			r.SetBasicAuth("admin", "test-password")
			res, err := server.Client().Do(r)
			if err != nil {
				statuses <- -1
				return
			}
			io.Copy(io.Discard, res.Body)
			res.Body.Close()
			statuses <- res.StatusCode
		}(i)
	}
	wg.Wait()
	close(statuses)
	created, conflicts := 0, 0
	for st := range statuses {
		switch st {
		case http.StatusCreated:
			created++
		case http.StatusPreconditionFailed:
			conflicts++
		}
	}
	if created != 1 || conflicts != 5 {
		t.Fatalf("If-None-Match race: created=%d conflicts=%d, want 1 and 5", created, conflicts)
	}

	// Concurrent range reads (AutoSync-style parallel readStream) plus PROPFIND must not serialize on writers.
	sizes := []int64{0, 16, 32, 64, 96, 112}
	results := make(chan string, len(sizes)*2)
	for _, off := range sizes {
		wg.Add(2)
		go func(o int64) {
			defer wg.Done()
			r, _ := http.NewRequest("GET", server.URL+"/dav/bucket/chunked.mp4", nil)
			r.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", o, o+15))
			r.SetBasicAuth("admin", "test-password")
			res, err := server.Client().Do(r)
			if err != nil {
				results <- "error"
				return
			}
			b, _ := io.ReadAll(res.Body)
			res.Body.Close()
			if res.StatusCode != http.StatusPartialContent || !bytes.Equal(b, chunkBody[o:o+16]) {
				results <- fmt.Sprintf("bad range %d: status %d body %q", o, res.StatusCode, b)
				return
			}
			results <- "ok"
		}(off)
		go func(n int) {
			defer wg.Done()
			pf, _ := http.NewRequest("PROPFIND", server.URL+"/dav/bucket/", strings.NewReader(`<?xml version="1.0"?><D:propfind xmlns:D="DAV:"><D:prop><D:getcontentlength/></D:prop></D:propfind>`))
			pf.Header.Set("Depth", "1")
			pf.Header.Set("Content-Type", "application/xml")
			pf.SetBasicAuth("admin", "test-password")
			res, err := server.Client().Do(pf)
			if err != nil {
				results <- "propfind error"
				return
			}
			io.Copy(io.Discard, res.Body)
			res.Body.Close()
			if res.StatusCode != http.StatusMultiStatus {
				results <- fmt.Sprintf("propfind status %d", res.StatusCode)
				return
			}
			results <- "ok"
		}(int(off))
	}
	wg.Wait()
	close(results)
	for r := range results {
		if r != "ok" {
			t.Fatal(r)
		}
	}
}

func TestDAVMetadataBypassesOccupiedUploadGate(t *testing.T) {
	filesystem := &smokeFS{files: map[string]smokeFile{
		"/bucket":           {entry: core.Entry{ID: 1, Path: "/bucket", Name: "bucket", IsDir: true}},
		"/bucket/video.bin": {entry: core.Entry{ID: 2, Path: "/bucket/video.bin", Name: "video.bin", Size: 4, ModTime: time.Unix(1700000000, 0).UTC()}, data: []byte("abcd")},
	}}
	s, err := newTestServer(t, Config{}, filesystem, smokeAccounts{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(context.Background())

	// Simulate a long multi-GB upload holding the transport mutation gate.
	s.gate <- struct{}{}
	defer func() {
		select {
		case <-s.gate:
		default:
		}
	}()

	done := make(chan error, 1)
	go func() {
		check := func(method, target, body string, want int, headers map[string]string) error {
			r := httptest.NewRequest(method, "http://guludrive.test"+target, strings.NewReader(body))
			r.SetBasicAuth("admin", "test-password")
			for k, v := range headers {
				r.Header.Set(k, v)
			}
			w := httptest.NewRecorder()
			s.Handler().ServeHTTP(w, r)
			if w.Code != want {
				return fmt.Errorf("%s %s: status %d, want %d (%s)", method, target, w.Code, want, w.Body.String())
			}
			return nil
		}
		if err := check("PROPPATCH", "/dav/bucket/video.bin", `<D:propertyupdate xmlns:D="DAV:" xmlns:S="se:"><D:set><D:prop><S:meta>v1</S:meta></D:prop></D:set></D:propertyupdate>`, 207, map[string]string{"Content-Type": "application/xml"}); err != nil {
			done <- err
			return
		}
		if err := check("LOCK", "/dav/bucket/lock-null.bin", `<D:lockinfo xmlns:D="DAV:"><D:lockscope><D:exclusive/></D:lockscope><D:locktype><D:write/></D:locktype></D:lockinfo>`, 201, map[string]string{"Content-Type": "application/xml"}); err != nil {
			done <- err
			return
		}
		if err := check("GET", "/dav/bucket/video.bin", "", 200, nil); err != nil {
			done <- err
			return
		}
		done <- nil
	}()

	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("DAV PROPPATCH/LOCK/GET blocked behind occupied upload gate")
	}
}
