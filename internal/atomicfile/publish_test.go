package atomicfile

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPublishNewKeepsExistingDestinationAndUnpublishedSource(t *testing.T) {
	for _, strategy := range []struct {
		name string
		run  func(string, string) error
	}{
		{"native", PublishNew},
		{"link-fallback", func(src, dst string) error {
			return publishNew(src, dst, func(string, string) error { return errors.ErrUnsupported })
		}},
	} {
		t.Run(strategy.name, func(t *testing.T) {
			root := t.TempDir()
			first := filepath.Join(root, "completed #%.stage")
			second := filepath.Join(root, "other completed.stage")
			dest := filepath.Join(root, "published #%.db")
			writePublishFixture(t, first, "first complete snapshot", 0o640)
			writePublishFixture(t, second, "second complete snapshot", 0o600)
			firstInfo := publishFixtureInfo(t, first)
			secondInfo := publishFixtureInfo(t, second)
			if strategy.name == "link-fallback" {
				if err := os.Link(first, filepath.Join(root, "link-support")); err != nil {
					t.Skipf("staging filesystem does not support hard links: %v", err)
				}
			}
			if err := strategy.run(first, dest); err != nil {
				t.Fatal(err)
			}
			if err := strategy.run(second, dest); !errors.Is(err, os.ErrExist) {
				t.Fatalf("publish over existing destination: got %v, want ErrExist", err)
			}
			assertPublishFixture(t, dest, "first complete snapshot", firstInfo)
			assertPublishFixture(t, second, "second complete snapshot", secondInfo)
		})
	}
}

func TestPublishNewDoesNotClearReadOnlyDestination(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "stage")
	dst := filepath.Join(root, "existing")
	writePublishFixture(t, src, "staged", 0o600)
	writePublishFixture(t, dst, "existing", 0o400)
	t.Cleanup(func() { _ = os.Chmod(dst, 0o600) })
	info, err := os.Stat(dst)
	if err != nil {
		t.Fatal(err)
	}
	if err := PublishNew(src, dst); err == nil {
		t.Fatal("published over read-only destination")
	}
	assertPublishFixture(t, dst, "existing", info)
}

func writePublishFixture(t *testing.T, path, content string, perm os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), perm); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, perm); err != nil {
		t.Fatal(err)
	}
}

func assertPublishFixture(t *testing.T, path, content string, original os.FileInfo) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != content {
		t.Errorf("%s contains %q, want %q", path, got, content)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(original, info) || original.Mode().Perm() != info.Mode().Perm() {
		t.Errorf("%s changed file identity or mode: %v -> %v", path, original.Mode(), info.Mode())
	}
}

func TestPublishNewHandlesLongPaths(t *testing.T) {
	root := filepath.Join(t.TempDir(), strings.Repeat("nested", 24), strings.Repeat("subdir", 24))
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(root, "long #%.stage")
	dst := filepath.Join(root, "long #%.db")
	writePublishFixture(t, src, "complete long-path snapshot", 0o600)
	original := publishFixtureInfo(t, src)
	if err := PublishNew(src, dst); err != nil {
		t.Fatal(err)
	}
	assertPublishFixture(t, dst, "complete long-path snapshot", original)
}

func publishFixtureInfo(t *testing.T, path string) os.FileInfo {
	t.Helper()
	// A Windows path-based Stat may resolve identity lazily, after src moved.
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		t.Fatal(err)
	}
	return info
}
