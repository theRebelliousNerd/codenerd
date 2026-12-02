//go:build unix

package mangle

import (
	"os"

	"golang.org/x/sys/unix"
)

// Inherited descriptors are usually blocking and os.Stdin.Close cannot wake
// their blocked reads. Wrap a nonblocking duplicate so the Go poller owns the
// read and Close can interrupt it. Preserve the host's descriptor and flags.
func lspStdin(in *os.File) (*os.File, func(), error) {
	raw, err := in.SyscallConn()
	if err != nil {
		return nil, nil, err
	}
	var flags, dup int
	var fdErr error
	err = raw.Control(func(fd uintptr) {
		flags, fdErr = unix.FcntlInt(fd, unix.F_GETFL, 0)
		if fdErr != nil {
			return
		}
		dup, fdErr = unix.FcntlInt(fd, unix.F_DUPFD_CLOEXEC, 0)
		if fdErr != nil {
			return
		}
		if setErr := unix.SetNonblock(dup, true); setErr != nil {
			_ = unix.Close(dup)
			fdErr = setErr
		}
	})
	if err != nil {
		return nil, nil, err
	}
	if fdErr != nil {
		return nil, nil, fdErr
	}

	input := os.NewFile(uintptr(dup), in.Name())
	return input, func() {
		_ = input.Close()
		_ = raw.Control(func(fd uintptr) {
			_, _ = unix.FcntlInt(fd, unix.F_SETFL, flags)
		})
	}, nil
}
