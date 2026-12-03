package atomicfile

import (
	"errors"
	"os"
)

// PublishNew publishes a completed staging file without replacing an existing
// destination. The two paths must be on the same filesystem. A platform that
// cannot rename exclusively may use an exclusive hard link and leave src for
// the caller's staging cleanup.
func PublishNew(src, dst string) error {
	return publishNew(src, dst, renameNoReplace)
}

func publishNew(src, dst string, rename func(string, string) error) error {
	err := rename(src, dst)
	if errors.Is(err, errors.ErrUnsupported) {
		return os.Link(src, dst)
	}
	if err != nil {
		return &os.LinkError{Op: "publish", Old: src, New: dst, Err: err}
	}
	return nil
}
