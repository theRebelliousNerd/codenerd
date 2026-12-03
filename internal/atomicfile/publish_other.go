//go:build !linux && !darwin && !windows

package atomicfile

import "errors"

func renameNoReplace(_, _ string) error {
	return errors.ErrUnsupported
}
