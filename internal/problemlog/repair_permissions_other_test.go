//go:build !windows

package problemlog

import (
	"os"
	"testing"
)

func denyLedgerDirectoryCreate(t *testing.T, path string) func() error {
	t.Helper()
	if err := os.Chmod(path, 0o500); err != nil {
		t.Skipf("cannot simulate native directory write denial: %v", err)
	}
	restore := func() error { return os.Chmod(path, 0o700) }
	t.Cleanup(func() {
		if err := restore(); err != nil {
			t.Error(err)
		}
	})
	return restore
}
