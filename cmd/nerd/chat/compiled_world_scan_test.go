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
	fixtures := []struct{ path, key, source string }{
		{"worker.C", "app.Render", "namespace app { int Render() { return 1; } }\n"},
		{"worker.rb", "Worker.self.run", "class Worker\n  def self.run = 1\nend\n"},
	}
	for _, fixture := range fixtures {
		require.NoError(t, os.WriteFile(filepath.Join(root, fixture.path), []byte(fixture.source), 0o644))
	}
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
	for _, fixture := range fixtures {
		seen := false
		for _, definition := range definitions {
			if types.ExtractString(definition.Args[0]) == fixture.path && types.ExtractString(definition.Args[1]) == fixture.path+":"+fixture.key {
				seen = true
			}
		}
		require.True(t, seen, "missing declaration for %s in %v", fixture.path, definitions)
	}
}
