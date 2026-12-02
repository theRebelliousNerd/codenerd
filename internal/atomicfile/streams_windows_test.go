package atomicfile

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestWindowsWriteFilePreservingModeRetainsNamedDataStream(t *testing.T) {
	path := filepath.Join(t.TempDir(), "source.go")
	writeStreamFixture(t, path, "package old\n")
	requireNamedStreams(t, path)
	notes := strings.Repeat("benign source note\n", 5000)
	writeStreamFixture(t, path+":notes", notes)
	held, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	if err := WriteFilePreservingMode(path, []byte("package updated\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	assertStreamFixture(t, path, "package updated\n")
	assertStreamFixture(t, path+":notes", notes)
	if data, err := io.ReadAll(held); err != nil || string(data) != "package old\n" {
		t.Fatalf("old reader got %q, %v", data, err)
	}
}

func TestWindowsPrivateStageKeepsItsOwnStreamsAndMergesMissingStreams(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "destination")
	stage := filepath.Join(root, "candidate")
	writeStreamFixture(t, path, "old")
	requireNamedStreams(t, path)
	writeStreamFixture(t, path+":notes", "original notes")
	writeStreamFixture(t, path+":other", "original other")
	writeStreamFixture(t, stage, "next")
	writeStreamFixture(t, stage+":notes", "candidate notes")
	if err := ReplacePrivateStage(stage, path); err != nil {
		t.Fatal(err)
	}
	assertStreamFixture(t, path, "next")
	assertStreamFixture(t, path+":notes", "candidate notes")
	assertStreamFixture(t, path+":other", "original other")
}

func TestWindowsPrivateStageStreamFailureLeavesOriginalAndSuppliedStream(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "destination")
	stage := filepath.Join(root, "candidate")
	writeStreamFixture(t, path, "old")
	requireNamedStreams(t, path)
	writeStreamFixture(t, path+":locked", "original notes")
	writeStreamFixture(t, stage, "next")
	writeStreamFixture(t, stage+":notes", "candidate notes")
	// A writer opened before the snapshot blocks its read-only sharing.
	busy, err := os.OpenFile(path+":locked", os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	if err := ReplacePrivateStage(stage, path); err == nil {
		t.Fatal("published a private stage without reading the locked stream")
	}
	if err := busy.Close(); err != nil {
		t.Fatal(err)
	}
	assertStreamFixture(t, path, "old")
	assertStreamFixture(t, path+":locked", "original notes")
	assertStreamFixture(t, stage, "next")
	assertStreamFixture(t, stage+":notes", "candidate notes")
}

func requireNamedStreams(t *testing.T, path string) {
	t.Helper()
	f, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var flags uint32
	if err := windows.GetVolumeInformationByHandle(windows.Handle(f.Fd()), nil, 0, nil, nil, &flags, nil, 0); err != nil {
		t.Fatal(err)
	}
	if flags&windows.FILE_NAMED_STREAMS == 0 {
		t.Skip("temporary filesystem does not support named streams")
	}
}

func writeStreamFixture(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func assertStreamFixture(t *testing.T, path, want string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil || string(got) != want {
		t.Fatalf("file %s yielded %d bytes, %v; want %d bytes", path, len(got), err, len(want))
	}
}
