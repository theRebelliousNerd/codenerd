package evidence

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"golang.org/x/sys/windows"
)

// Windows can open a file through a reparse path even when resolving each
// lexical ancestor with EvalSymlinks fails. Read the name of the open target
// and use that spelling for subsequent path checks and subprocess launches.
func executablePathFromOpen(_ string, f *os.File) (string, error) {
	defer runtime.KeepAlive(f)
	buf := make([]uint16, 260)
	for {
		n, err := windows.GetFinalPathNameByHandle(windows.Handle(f.Fd()), &buf[0], uint32(len(buf)), 0)
		if err != nil {
			return "", err
		}
		if n >= uint32(len(buf)) {
			buf = make([]uint16, n+1)
			continue
		}
		path := windows.UTF16ToString(buf[:n])
		switch {
		case strings.HasPrefix(path, `\\?\UNC\`):
			path = `\\` + strings.TrimPrefix(path, `\\?\UNC\`)
		case strings.HasPrefix(path, `\\?\`):
			path = strings.TrimPrefix(path, `\\?\`)
		}
		if !filepath.IsAbs(path) {
			return "", fmt.Errorf("open Go executable has no absolute DOS path: %q", path)
		}
		return filepath.Clean(path), nil
	}
}
