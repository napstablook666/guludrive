package workspace

import (
	"fmt"
	"net/url"
	"strings"
)

// PreviewURL returns the browser preview endpoint used by the native client
// and the web file list. The path is encoded as one query value so Unicode,
// spaces and slash-separated storage paths remain unambiguous.
func PreviewURL(serverURL, filePath string) (string, error) {
	base, err := url.Parse(serverURL)
	if err != nil || base.Scheme == "" || base.Host == "" {
		return "", fmt.Errorf("invalid server URL")
	}
	query := base.Query()
	query.Set("path", strings.TrimPrefix(filePath, "/"))
	query.Set("disposition", "inline")
	base.Path = "/api/file"
	base.RawQuery = query.Encode()
	return base.String(), nil
}
