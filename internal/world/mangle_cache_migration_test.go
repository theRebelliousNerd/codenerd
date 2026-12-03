package world

import (
	"path/filepath"
	"testing"

	"codenerd/internal/core"
	"codenerd/internal/store"

	"github.com/stretchr/testify/require"
)

func TestMangleFastSymbolMigrationReplacesOldRowsForUnchangedSource(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	const path = "rules.mg"
	writeWorkspaceFile(t, root, path, "qualified.item().\n")
	writeWorkspaceFile(t, root, "keep.txt", "unchanged")

	db, err := store.NewLocalStore(filepath.Join(t.TempDir(), "world.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	kernel, err := core.NewRealKernelWithWorkspace(root)
	require.NoError(t, err)
	scanner := NewScanner()
	opts := IncrementalOptions{SkipWhenUnchanged: true}
	full, err := scanner.Refresh(ctx, root, db, kernel, opts)
	require.NoError(t, err)
	require.True(t, full.Full)

	// Simulate the old splitter's truncated predicate in both live and
	// persisted fast facts, with the original hash and timestamp.
	const want, stale = "pred:qualified.item/0", "pred:item/0"
	rows, fingerprint, err := db.LoadWorldFactsForFile(path, "fast")
	require.NoError(t, err)
	var old, replaced core.Fact
	for i, row := range rows {
		if row.Predicate != "symbol_graph" || row.Args[0] != want {
			continue
		}
		replaced = core.Fact{Predicate: row.Predicate, Args: append([]any(nil), row.Args...)}
		rows[i].Args[0] = stale
		rows[i].Args[4] = "item/0"
		old = core.Fact{Predicate: row.Predicate, Args: rows[i].Args}
	}
	require.Equal(t, "symbol_graph", replaced.Predicate)
	require.NoError(t, db.ReplaceWorldFactsForFile(path, "fast", fingerprint, rows))
	require.NoError(t, kernel.RetractExactFact(replaced))
	require.NoError(t, kernel.Assert(old))
	cache := NewFileCache(root)
	cache.markCompiledSymbols(physicalFixturePath(t, filepath.Join(root, path)), 0)
	require.NoError(t, cache.Save())

	migrated, err := scanner.Refresh(ctx, root, db, kernel, opts)
	require.NoError(t, err)
	require.Len(t, migrated.ChangedFiles, 1)
	live, err := kernel.Query("symbol_graph")
	require.NoError(t, err)
	var forFile []any
	for _, f := range live {
		if f.Args[3] == path {
			forFile = append(forFile, f.Args[0])
		}
	}
	require.Equal(t, []any{want}, forFile)

	rows, _, err = db.LoadWorldFactsForFile(path, "fast")
	require.NoError(t, err)
	var saved []any
	for _, row := range rows {
		if row.Predicate == "symbol_graph" {
			saved = append(saved, row.Args[0])
		}
	}
	require.Equal(t, []any{want}, saved)
	steady, err := scanner.Refresh(ctx, root, db, kernel, opts)
	require.NoError(t, err)
	require.True(t, steady.Unchanged)
}
