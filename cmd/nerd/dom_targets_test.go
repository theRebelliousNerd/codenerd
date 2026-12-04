package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"codenerd/internal/tools"
)

func TestResolveDOMTarget(t *testing.T) {
	base, err := tools.CanonicalWorkspaceRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(base, "workspace")
	sub := filepath.Join(root, "sub")
	outside := filepath.Join(base, "elsewhere")
	for _, dir := range []string{sub, filepath.Join(outside, "sub")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{
		filepath.Join(root, "go.mod"),
		filepath.Join(root, "file.go"),
		filepath.Join(root, "root-only.go"),
		filepath.Join(sub, "file.go"),
		filepath.Join(outside, "sub", "file.go"),
	} {
		if err := os.WriteFile(path, []byte("fixture\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, item := range []struct {
		name, cwd, workspace, target, want string
		err                                error
	}{
		{name: "outside CWD with same-name file", cwd: outside, workspace: "../workspace", target: "sub/file.go", want: filepath.Join(sub, "file.go")},
		{name: "existing CWD target wins", cwd: sub, workspace: root, target: "file.go", want: filepath.Join(sub, "file.go")},
		{name: "workspace fallback from inside", cwd: sub, workspace: root, target: "root-only.go", want: filepath.Join(root, "root-only.go")},
		{name: "absolute contained file", cwd: outside, workspace: root, target: filepath.Join(root, "file.go"), want: filepath.Join(root, "file.go")},
		{name: "relative from outside through parent", cwd: outside, workspace: root, target: "../workspace/file.go", want: filepath.Join(root, "file.go")},
		{name: "inferred Go root", cwd: sub, target: "file.go", want: filepath.Join(sub, "file.go")},
		{name: "outside absolute file", cwd: root, workspace: root, target: filepath.Join(outside, "sub", "file.go"), err: tools.ErrPathOutsideWorkspace},
		{name: "relative escape", cwd: root, workspace: root, target: "../elsewhere/sub/file.go", err: tools.ErrPathOutsideWorkspace},
		{name: "missing relative file", cwd: outside, workspace: root, target: "missing.go", err: os.ErrNotExist},
	} {
		t.Run(item.name, func(t *testing.T) {
			t.Chdir(item.cwd)
			gotRoot, gotFile, err := resolveDOMTarget(t.Context(), item.workspace, item.target)
			if item.err != nil {
				if !errors.Is(err, item.err) {
					t.Fatalf("resolved (%q, %q), error %v; want %v", gotRoot, gotFile, err, item.err)
				}
				return
			}
			if err != nil || gotRoot != root || gotFile != item.want {
				t.Fatalf("resolved (%q, %q), error %v; want (%q, %q)", gotRoot, gotFile, err, root, item.want)
			}
		})
	}

	t.Run("CWD symlink escape refuses workspace fallback", func(t *testing.T) {
		link := filepath.Join(sub, "escape.go")
		if err := os.Symlink(filepath.Join(outside, "sub", "file.go"), link); err != nil {
			t.Skipf("could not create symlink: %v", err)
		}
		if err := os.WriteFile(filepath.Join(root, "escape.go"), []byte("fallback\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Chdir(sub)
		if _, _, err := resolveDOMTarget(t.Context(), root, "escape.go"); !errors.Is(err, tools.ErrPathOutsideWorkspace) {
			t.Fatalf("expected symlink escape refusal, got %v", err)
		}
	})
}
