package workspace

import "testing"

func TestPreviewURLKeepsUnicodePathInQuery(t *testing.T) {
	got, err := PreviewURL("http://127.0.0.1:8787", "/照片/视频 01.mp4")
	if err != nil {
		t.Fatal(err)
	}
	want := "http://127.0.0.1:8787/api/file?disposition=inline&path=%E7%85%A7%E7%89%87%2F%E8%A7%86%E9%A2%91+01.mp4"
	if got != want {
		t.Fatalf("PreviewURL() = %q, want %q", got, want)
	}
}
