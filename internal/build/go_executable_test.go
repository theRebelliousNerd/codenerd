package build

import (
	"io"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestProbeGoExecutableIdentifiesTheSelectedProgram(t *testing.T) {
	goName := "go"
	if runtime.GOOS == "windows" {
		goName += ".exe"
	}
	goPath := filepath.Join(runtime.GOROOT(), "bin", goName)
	if err := ProbeGoExecutable(t.Context(), goPath); err != nil {
		t.Fatalf("selected Go toolchain %q: %v", goPath, err)
	}
	t.Run("other successful version command", func(t *testing.T) {
		git, err := exec.LookPath("git")
		if err != nil {
			t.Skip("git unavailable for version comparison")
		}
		if err := ProbeGoExecutable(t.Context(), git); err == nil || !strings.Contains(err.Error(), "unexpected go version output") {
			t.Fatalf("git version must succeed as a process and fail Go identification: %v", err)
		}
	})
}

func TestGoVersionOutputBoundsStreamCopies(t *testing.T) {
	// LimitReader suppresses the source's WriterTo optimization. The cap must
	// also hold if io.Copy asks the destination to read the stream directly.
	const size = 4097
	source := io.LimitReader(strings.NewReader(strings.Repeat("x", size)), size)
	var output goVersionOutput
	copied, err := io.Copy(&output, source)
	if err == nil || copied != size-1 || output.buffer.Len() != size-1 {
		t.Fatalf("copied %d bytes, retained %d, error %v", copied, output.buffer.Len(), err)
	}
}
