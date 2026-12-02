package corpusoutput

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

func publishNew(src, dst string) error {
	err := unix.Renameat2(unix.AT_FDCWD, src, unix.AT_FDCWD, dst, unix.RENAME_NOREPLACE)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, unix.ENOSYS), errors.Is(err, unix.EINVAL), errors.Is(err, unix.EOPNOTSUPP):
		// The kernel or filesystem rejected the flag. Linking still fails
		// if the name is occupied, and the caller removes the staging name.
		return os.Link(src, dst)
	default:
		return &os.LinkError{Op: "rename without replacement", Old: src, New: dst, Err: err}
	}
}
