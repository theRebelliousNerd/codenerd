//go:build !linux

package selfrestart

import "os"

func platformExecIdentity(expected Identity, argv, envv []string) error {
	st, err := os.Stat(expected.Path)
	if err != nil {
		return err
	}
	if err := checkExecutableIdentity(expected, st); err != nil {
		return err
	}
	return platformExec(expected.Path, argv, envv)
}
