//go:build !windows

package research

import (
	"errors"
	"syscall"
)

func isResearchConnectionRefused(err error) bool {
	return errors.Is(err, syscall.ECONNREFUSED)
}
