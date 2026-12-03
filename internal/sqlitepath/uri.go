// Package sqlitepath encodes filesystem names for SQLite's filename URI syntax.
package sqlitepath

import (
	"io/fs"
	"net/url"
	"path/filepath"
	"runtime"
	"strings"
)

// URI names the literal file at path with the caller's encoded SQLite options.
// query is the portion following '?' and may be empty. Callers that accept raw
// driver DSNs or SQLite's special temporary and memory names handle those first.
func URI(path, query string) (string, error) {
	if err := validateFilename(path); err != nil {
		return "", err
	}
	if runtime.GOOS == "windows" && !filepath.IsAbs(path) {
		// Windows resolves drive-relative paths against that drive's own cwd.
		var err error
		path, err = filepath.Abs(path)
		if err != nil {
			return "", err
		}
	}
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(path), RawQuery: query}
	switch {
	case runtime.GOOS == "windows" && (strings.HasPrefix(u.Path, "//?/") || strings.HasPrefix(u.Path, "//./")):
		// Device paths require their native backslashes, including the prefix.
		u.Opaque = (&url.URL{Path: filepath.FromSlash(path)}).EscapedPath()
	case strings.HasPrefix(u.Path, "/"):
		// An empty authority also keeps UNC names in the path component.
	case runtime.GOOS == "windows":
		u.Path = "/" + u.Path
	default:
		// file:./ also keeps relative names such as :memory: literal.
		u.Opaque = "./" + u.EscapedPath()
	}
	return u.String(), nil
}

func validateFilename(path string) error {
	if path == "" || strings.IndexByte(path, 0) >= 0 {
		return &fs.PathError{Op: "encode SQLite filename", Path: path, Err: fs.ErrInvalid}
	}
	return nil
}
