package atomicfile

import (
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestReplaceWithReadersOnSourceAndDestination(t *testing.T) {
	root := t.TempDir()
	stage := filepath.Join(root, "staging")
	if err := os.Mkdir(stage, 0o755); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(stage, "candidate")
	dst := filepath.Join(root, "committed")
	for path, content := range map[string]string{src: "next", dst: "previous"} {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	next, err := Open(src)
	if err != nil {
		t.Fatal(err)
	}
	defer next.Close()
	previous, err := Open(dst)
	if err != nil {
		t.Fatal(err)
	}
	defer previous.Close()

	if err := Replace(src, dst); err != nil {
		t.Fatal(err)
	}
	for handle, want := range map[*os.File]string{next: "next", previous: "previous"} {
		data, err := io.ReadAll(handle)
		if err != nil || string(data) != want {
			t.Fatalf("open generation: got %q, %v; want %q", data, err, want)
		}
	}
	if data, err := os.ReadFile(dst); err != nil || string(data) != "next" {
		t.Fatalf("published generation is %q, %v", data, err)
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Fatalf("stage still exists: %v", err)
	}
}
