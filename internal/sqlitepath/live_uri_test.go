package sqlitepath

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestLiveURIPreservesOptionsAndMissingLeafSemantics(t *testing.T) {
	root := t.TempDir()
	if physical, err := filepath.EvalSymlinks(root); err == nil {
		root = physical
	}
	const query = "mode=ro&_busy_timeout=501"
	missingParent := filepath.Join(root, "new-directory")
	missing := filepath.Join(missingParent, "live.db")
	if _, err := LiveURI(missing, query, false); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("existing-only URI of missing file: %v", err)
	}
	got, err := LiveURI(missing, query, true)
	want, uriErr := URI(missing, query)
	if err != nil || uriErr != nil || got != want {
		t.Fatalf("missing path URI = %q, %v, want %q (%v)", got, err, want, uriErr)
	}
	if _, err := os.Stat(missingParent); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("URI encoder provisioned a parent directory: %v", err)
	}
}

func TestLiveURIFollowsPhysicalParentAlias(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	parent := filepath.Join(root, "live directory")
	if err := os.Mkdir(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(root, "alias")
	if err := os.Symlink(parent, alias); err != nil {
		t.Skipf("workspace symlink unavailable: %v", err)
	}
	const query = "mode=rwc&_txlock=immediate"
	got, err := LiveURI(filepath.Join(alias, "new.db"), query, true)
	want, lexicalErr := URI(filepath.Join(parent, "new.db"), query)
	if err != nil || lexicalErr != nil || got != want {
		t.Fatalf("aliased new filename = %q, %v, want %q (%v)", got, err, want, lexicalErr)
	}
}

func TestLiveURIResolvesSymlinkBeforeParentTraversal(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX symlink/.. traversal")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	physicalDir := filepath.Join(root, "physical")
	nestedDir := filepath.Join(physicalDir, "nested")
	if err := os.MkdirAll(nestedDir, 0o700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(root, "alias")
	if err := os.Symlink(nestedDir, alias); err != nil {
		t.Skipf("workspace symlink unavailable: %v", err)
	}
	physical := filepath.Join(physicalDir, "live.db")
	if err := os.WriteFile(physical, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	sep := string(filepath.Separator)
	got, err := LiveURI(alias+sep+".."+sep+"live.db", "mode=ro", false)
	want, lexicalErr := URI(physical, "mode=ro")
	if err != nil || lexicalErr != nil || got != want {
		t.Fatalf("traversal through alias = %q, %v, want %q (%v)", got, err, want, lexicalErr)
	}
}
