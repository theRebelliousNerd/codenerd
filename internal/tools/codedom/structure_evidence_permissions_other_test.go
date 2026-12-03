//go:build !windows

package codedom_test

import (
	"errors"
	"io/fs"
	"os"
	"testing"
)

func denyDirectoryEnumeration(t *testing.T, path string) (func(), bool) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	restore := func() {
		t.Helper()
		if err := os.Chmod(path, info.Mode().Perm()); err != nil {
			t.Errorf("restore test directory mode: %v", err)
		}
	}
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restore)
	if _, err := os.ReadDir(path); err == nil && os.Geteuid() == 0 {
		t.Skip("the effective user can enumerate a mode-000 directory")
	} else if !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("test directory enumeration did not fail with permission denied: %v", err)
	}
	return restore, true
}
