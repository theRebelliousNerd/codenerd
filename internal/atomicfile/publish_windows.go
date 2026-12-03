package atomicfile

import (
	"errors"
	"strings"

	"golang.org/x/sys/windows"
)

func renameNoReplace(src, dst string) error {
	from, err := publishWindowsPath(src)
	if err != nil {
		return err
	}
	to, err := publishWindowsPath(dst)
	if err != nil {
		return err
	}
	// Without REPLACE_EXISTING or COPY_ALLOWED, this is a same-volume
	// rename that fails when another publisher owns the destination.
	err = windows.MoveFileEx(from, to, windows.MOVEFILE_WRITE_THROUGH)
	switch err {
	case windows.ERROR_CALL_NOT_IMPLEMENTED, windows.ERROR_INVALID_FUNCTION, windows.ERROR_NOT_SUPPORTED:
		return errors.ErrUnsupported
	default:
		return err
	}
}

func publishWindowsPath(path string) (*uint16, error) {
	full, err := windows.FullPath(path)
	if err != nil {
		return nil, err
	}
	if len(full) >= 248 && !strings.HasPrefix(full, `\\?\`) && !strings.HasPrefix(full, `\\.\`) {
		if strings.HasPrefix(full, `\\`) {
			full = `\\?\UNC\` + full[2:]
		} else {
			full = `\\?\` + full
		}
	}
	return windows.UTF16PtrFromString(full)
}
