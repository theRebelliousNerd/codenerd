package world

import (
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"codenerd/internal/core"
	"codenerd/internal/store"
	"codenerd/internal/types"

	"github.com/stretchr/testify/require"
)

func TestCPPWorldMigratesMemberKindOnUnchangedSource(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	const path = "device.C"
	const stablePath = "Fixture.java"
	const ref = path + ":api.Device.run#2"
	writeWorkspaceFile(t, root, path, "namespace api {\nclass Device { public: int run(); };\nint Device::run() { return 1; }\n}\n")
	writeWorkspaceFile(t, root, stablePath, "public class Fixture { public int count() { return 1; } }\n")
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

	deep, err := EnsureDeepFactsInRoot(ctx, root, []string{path, stablePath}, db, 1)
	require.NoError(t, err)
	require.NoError(t, ApplyDeepResult(kernel, db, deep))
	stableRows, stableStamp, err := db.LoadWorldFactsForFile(stablePath, "deep")
	require.NoError(t, err)
	require.NotEmpty(t, stableRows)
	require.True(t, strings.HasPrefix(stableStamp, compiledSymbolStamp))

	for _, values := range []struct {
		depth, predicate string
		idSlot, kindSlot int
	}{
		{"fast", "symbol_graph", 0, 1},
		{"deep", "code_defines", 1, 2},
	} {
		rows, fingerprint, err := db.LoadWorldFactsForFile(path, values.depth)
		require.NoError(t, err)
		seeded := false
		for i, row := range rows {
			if row.Predicate != values.predicate || types.ExtractString(row.Args[values.idSlot]) != ref {
				continue
			}
			require.Equal(t, "/method", types.ExtractString(row.Args[values.kindSlot]))
			require.NoError(t, kernel.RetractExactFact(core.Fact{Predicate: row.Predicate, Args: row.Args}))
			rows[i].Args[values.kindSlot] = core.MangleAtom("/function")
			require.NoError(t, kernel.Assert(core.Fact{Predicate: row.Predicate, Args: rows[i].Args}))
			seeded = true
		}
		require.True(t, seeded, values.depth)
		if values.depth == "deep" {
			fingerprint = compiledSymbolStamp + strings.TrimPrefix(fingerprint, cppSymbolStamp)
		}
		require.NoError(t, db.ReplaceWorldFactsForFile(path, values.depth, fingerprint, rows))
	}
	cache := NewFileCache(root)
	cache.markCompiledSymbols(physicalFixturePath(t, filepath.Join(root, path)), compiledSymbolVersion)
	require.NoError(t, cache.Save())

	migrated, err := scanner.Refresh(ctx, root, db, kernel, opts)
	require.NoError(t, err)
	require.Equal(t, []string{physicalFixturePath(t, filepath.Join(root, path))}, migrated.ChangedFiles)
	retained, retainedStamp, err := db.LoadWorldFactsForFile(stablePath, "deep")
	require.NoError(t, err)
	require.Equal(t, stableRows, retained)
	require.Equal(t, stableStamp, retainedStamp)
	rows, err := kernel.Query("symbol_graph(" + strconv.Quote(ref) + ", Kind, _, _, _)")
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, "/method", types.ExtractString(rows[0].Args[1]))
	findCompiledDefinition(t, kernel, path, ref, 0)

	deep, err = EnsureDeepFactsInRoot(ctx, root, []string{path, stablePath}, db, 1)
	require.NoError(t, err)
	require.Equal(t, 1, deep.FilesParsed)
	require.NoError(t, ApplyDeepResult(kernel, db, deep))
	rows, err = kernel.Query("code_defines(" + strconv.Quote(path) + ", " + strconv.Quote(ref) + ", Kind, 3, 3)")
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, "/method", types.ExtractString(rows[0].Args[2]))
	steady, err := scanner.Refresh(ctx, root, db, kernel, opts)
	require.NoError(t, err)
	require.True(t, steady.Unchanged)

	// Older compiled projections still upgrade to the current version for
	// their own language.
	cache = NewFileCache(root)
	javaPath := physicalFixturePath(t, filepath.Join(root, stablePath))
	cache.markCompiledSymbols(javaPath, compiledSymbolVersion-1)
	require.NoError(t, cache.Save())
	legacyStamp := "codemodel" + strconv.Itoa(compiledSymbolVersion-1) + "|"
	require.NoError(t, db.ReplaceWorldFactsForFile(stablePath, "deep", legacyStamp+strings.TrimPrefix(stableStamp, compiledSymbolStamp), stableRows))
	migrated, err = scanner.Refresh(ctx, root, db, kernel, opts)
	require.NoError(t, err)
	require.Equal(t, []string{javaPath}, migrated.ChangedFiles)
	deep, err = EnsureDeepFactsInRoot(ctx, root, []string{path, stablePath}, db, 1)
	require.NoError(t, err)
	require.Equal(t, 1, deep.FilesParsed)
	_, retainedStamp, err = db.LoadWorldFactsForFile(stablePath, "deep")
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(retainedStamp, compiledSymbolStamp))
}
