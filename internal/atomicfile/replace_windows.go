//go:build windows

package atomicfile

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

const replaceRetryBudget = 2 * time.Second

// Staged writes use one same-volume rename. Go's Windows Root.Rename tries
// FILE_RENAME_POSIX_SEMANTICS, with a native rename fallback for filesystems
// that lack it. Unlike ReplaceFileW, it never removes the destination before
// publishing the replacement. Readers using Open share delete access, so
// they can continue reading their generation after a successful rename.
func replaceExisting(src, dst string) (err error) {
	defer func() {
		if err == nil {
			return
		}
		var link *os.LinkError
		if errors.As(err, &link) {
			err = link.Err
		}
		err = &os.LinkError{Op: "rename", Old: src, New: dst, Err: err}
	}()
	from, err := filepath.Abs(src)
	if err != nil {
		return err
	}
	to, err := filepath.Abs(dst)
	if err != nil {
		return err
	}
	// All staged writers prepare the replacement beside or below the
	// destination directory. Preserve the ordinary same-volume rename
	// contract for callers moving from elsewhere.
	rename := func() error { return os.Rename(from, to) }
	if dir := filepath.Dir(to); dir != to {
		if relative, relErr := filepath.Rel(dir, from); relErr == nil && filepath.IsLocal(relative) {
			root, openErr := os.OpenRoot(dir)
			if openErr != nil {
				return openErr
			}
			defer root.Close()
			rename = func() error { return root.Rename(relative, filepath.Base(to)) }
		}
	}

	backoff := time.Millisecond
	deadline := time.Now().Add(replaceRetryBudget)
	clearedReadOnly := false
	for {
		err = rename()
		if err == nil {
			return nil
		}
		switch {
		case errors.Is(err, syscall.ERROR_ACCESS_DENIED) && !clearedReadOnly:
			info, statErr := os.Lstat(to)
			if statErr != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o200 != 0 {
				return err
			}
			previous, openErr := Open(to)
			if openErr != nil {
				return err
			}
			defer previous.Close()
			// Snapshot the file identity from an open handle. On Windows a
			// path-based FileInfo can look up its file ID lazily.
			original, statErr := previous.Stat()
			if statErr != nil || !original.Mode().IsRegular() || original.Mode().Perm()&0o200 != 0 {
				return err
			}
			if chmodErr := os.Chmod(to, original.Mode().Perm()|0o200); chmodErr != nil {
				return err
			}
			clearedReadOnly = true
			defer func() {
				if err != nil {
					if current, statErr := os.Lstat(to); statErr == nil && os.SameFile(original, current) {
						_ = os.Chmod(to, original.Mode().Perm())
					}
				}
			}()
		case errors.Is(err, syscall.Errno(32)), // ERROR_SHARING_VIOLATION
			errors.Is(err, syscall.Errno(33)),   // ERROR_LOCK_VIOLATION
			errors.Is(err, syscall.Errno(1224)): // ERROR_USER_MAPPED_FILE
			wait := min(backoff, time.Until(deadline))
			if wait <= 0 {
				return err
			}
			time.Sleep(wait)
			backoff = min(backoff*2, 50*time.Millisecond)
		default:
			return err
		}
	}
}
