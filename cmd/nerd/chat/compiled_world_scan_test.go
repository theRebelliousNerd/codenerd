package chat

import (
	"os"
	"path/filepath"
	"testing"

	"codenerd/internal/core"
	"codenerd/internal/store"
	"codenerd/internal/types"
	"codenerd/internal/world"

	"github.com/stretchr/testify/require"
)

func TestEnsureDeepWorldFactsIncludesCompiledPaths(t *testing.T) {
	root := t.TempDir()
	const path = "worker.C"
	require.NoError(t, os.WriteFile(filepath.Join(root, path), []byte("namespace app { int Render() { return 1; } }\n"), 0o644))
	db, err := store.NewLocalStore(filepath.Join(t.TempDir(), "world.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	kernel, err := core.NewRealKernelWithWorkspace(root)
	require.NoError(t, err)
	model := Model{workspace: root, kernel: kernel, scanner: world.NewScanner(), localDB: db}
	_, err = model.scanner.Refresh(t.Context(), root, db, kernel, world.IncrementalOptions{})
	require.NoError(t, err)
	require.NoError(t, model.ensureDeepWorldFacts())
	definitions, err := kernel.Query("code_defines")
	require.NoError(t, err)
	seen := false
	for _, definition := range definitions {
		if types.ExtractString(definition.Args[0]) == path && types.ExtractString(definition.Args[1]) == "worker.C:app.Render" {
			seen = true
		}
	}
	require.True(t, seen, "missing C++ declaration in %v", definitions)
}
