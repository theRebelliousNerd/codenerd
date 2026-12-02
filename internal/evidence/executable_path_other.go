//go:build !windows

package evidence

import (
	"os"
	"path/filepath"
)

func executablePathFromOpen(abs string, _ *os.File) (string, error) {
	return filepath.EvalSymlinks(abs)
}
