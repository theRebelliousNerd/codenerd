//go:build linux || darwin

package executable

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestKindSkipsNamedPipeAndSymlink(t *testing.T) {
	root := t.TempDir()
	pipe := filepath.Join(root, "artifact.fifo")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "artifact")
	if err := os.Symlink(pipe, link); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{pipe, link} {
		done := make(chan bool, 1)
		go func() {
			_, binary := Kind(path)
			done <- binary
		}()
		select {
		case binary := <-done:
			if binary {
				t.Errorf("Kind(%q) classified a pipe as an executable", path)
			}
		case <-time.After(time.Second):
			t.Errorf("Kind(%q) blocked on a pipe without writers", path)
		}
	}
}
