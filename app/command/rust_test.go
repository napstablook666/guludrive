package command

import "testing"

func TestRustTargetForReleaseMatrix(t *testing.T) {
	cases := []struct {
		goos, goarch, target string
	}{
		{"linux", "amd64", "linux-amd64"},
		{"linux", "arm64", "linux-arm64"},
		{"windows", "amd64", "windows-amd64"},
		{"windows", "arm64", "windows-arm64"},
		{"darwin", "amd64", "darwin-amd64"},
		{"darwin", "arm64", "darwin-arm64"},
		{"freebsd", "amd64", ""},
		{"linux", "386", ""},
	}
	for _, tc := range cases {
		t.Run(tc.goos+"-"+tc.goarch, func(t *testing.T) {
			if got := rustTargetFor(tc.goos, tc.goarch); got != tc.target {
				t.Fatalf("rustTargetFor(%q, %q) = %q, want %q", tc.goos, tc.goarch, got, tc.target)
			}
		})
	}
}
