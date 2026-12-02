//go:build !windows

package atomicfile

import (
	"os"
	"path/filepath"
)

// replaceExisting atomically moves src onto dst. On POSIX a rename already
// replaces an open destination, so this is os.Rename.
func replaceExisting(src, dst string) error {
	return os.Rename(src, dst)
}

// POSIX atomic writes apply the caller's requested mode.
func preserveStagedAccess(_, _ string) error {
	return nil
}

func createStagedFile(destination, pattern string) (*os.File, error) {
	return os.CreateTemp(filepath.Dir(destination), pattern)
}

func createPrivateStagingDir(dir, pattern string) (string, error) {
	return os.MkdirTemp(dir, pattern)
}
