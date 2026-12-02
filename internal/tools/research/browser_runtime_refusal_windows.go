package research

import (
	"errors"
	"syscall"

	"golang.org/x/sys/windows"
)

func isResearchConnectionRefused(err error) bool {
	// ConnectEx returns a Winsock errno. Go's POSIX-compatible
	// ECONNREFUSED is a separate value on Windows.
	return errors.Is(err, windows.WSAECONNREFUSED) || errors.Is(err, syscall.ECONNREFUSED)
}
