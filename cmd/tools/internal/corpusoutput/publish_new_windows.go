package corpusoutput

import (
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

func publishNew(src, dst string) error {
	from, err := windowsPublicationPath(src)
	if err == nil {
		var to *uint16
		to, err = windowsPublicationPath(dst)
		if err == nil {
			// No REPLACE_EXISTING or COPY_ALLOWED flags: an occupied
			// destination or a cross-volume move fails without changing it.
			err = windows.MoveFileEx(from, to, 0)
		}
	}
	if err != nil {
		return &os.LinkError{Op: "rename without replacement", Old: src, New: dst, Err: err}
	}
	return nil
}

func windowsPublicationPath(path string) (*uint16, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	switch {
	case strings.HasPrefix(path, `\\?\`), strings.HasPrefix(path, `\\.\`):
	case strings.HasPrefix(path, `\\`):
		path = `\\?\UNC\` + path[2:]
	default:
		path = `\\?\` + path
	}
	return windows.UTF16PtrFromString(path)
}
