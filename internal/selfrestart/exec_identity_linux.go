package selfrestart

import (
	"fmt"
	"os"
	"syscall"
)

func platformExecIdentity(expected Identity, argv, envv []string) error {
	file, err := os.OpenFile(expected.Path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer file.Close()
	st, err := file.Stat()
	if err != nil {
		return err
	}
	if err := checkExecutableIdentity(expected, st); err != nil {
		return err
	}
	// Exec the open inode. A rename after validation cannot substitute another
	// binary for it. The descriptor is close-on-exec in the new program.
	return platformExec(fmt.Sprintf("/proc/self/fd/%d", file.Fd()), argv, envv)
}
