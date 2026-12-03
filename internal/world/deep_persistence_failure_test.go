package world

import (
	"path/filepath"
	"slices"
	"testing"

	"codenerd/internal/core"
	"codenerd/internal/store"
	"codenerd/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDeepCacheWriteFailurePreservesRetractionBasisOnRetry(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	const path, sibling = "sample.ts", "sibling.ts"
	db, err := store.NewLocalStore(filepath.Join(t.TempDir(), "world.db"))
	require.NoError(t, err)
	defer db.Close()
	kernel, err := core.NewRealKernelWithWorkspace(root)
	require.NoError(t, err)
	run := func() error {
		result, err := EnsureDeepFactsInRoot(ctx, root, []string{path, sibling}, db, 1)
		if err != nil {
			return err
		}
		return ApplyDeepResult(kernel, db, result)
	}
	writeWorkspaceFile(t, root, path, "export function original() { return 1; }\n")
	writeWorkspaceFile(t, root, sibling, "export function siblingOld() { return 1; }\n")
	require.NoError(t, run())
	sql := db.GetDB()
	_, err = sql.Exec(`CREATE TRIGGER fail_deep_insert BEFORE INSERT ON world_facts WHEN NEW.depth='deep' AND NEW.path='sample.ts'
		BEGIN SELECT RAISE(ABORT, 'injected deep write failure'); END`)
	require.NoError(t, err)
	writeWorkspaceFile(t, root, path, "export function intermediate() { return 2; }\n")
	writeWorkspaceFile(t, root, sibling, "export function siblingNew() { return 2; }\n")
	injected := run()
	_, err = sql.Exec("DROP TRIGGER fail_deep_insert")
	require.NoError(t, err)
	loaded, _, err := db.LoadWorldFactsForFile(path, "deep")
	require.NoError(t, err)
	require.Equal(t, []string{"sample.original"}, deepDefinitionNames(loaded), "trigger must roll back the persisted delete")
	loaded, _, err = db.LoadWorldFactsForFile(sibling, "deep")
	require.NoError(t, err)
	assert.Equal(t, []string{"sibling.siblingOld"}, deepDefinitionNames(loaded), "failed batch must also roll back its peer")
	// Verify the actual retry outcome before asserting the original API
	// error, so the baseline witness distinguishes stale rows from omitted reporting.
	writeWorkspaceFile(t, root, path, "export function final() { return 3; }\n")
	require.NoError(t, run())
	facts, err := kernel.Query("code_defines")
	require.NoError(t, err)
	var names []string
	for _, f := range facts {
		if file := types.ExtractString(f.Args[0]); file == path || file == sibling {
			names = append(names, types.ExtractString(f.Args[1]))
		}
	}
	slices.Sort(names)
	require.Equal(t, []string{"sample.final", "sibling.siblingNew"}, names, "failed attempt reported %v", injected)
	require.ErrorContains(t, injected, "injected deep write failure")
}

// A nil store is an explicit cache-free observation. An unavailable provided
// store cannot tell the caller which previous rows it must retract.
func TestDeepCacheReadFailureIsNotACacheMiss(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	const path = "sample.ts"
	writeWorkspaceFile(t, root, path, "export function current() { return 1; }\n")
	db, err := store.NewLocalStore(filepath.Join(t.TempDir(), "world.db"))
	require.NoError(t, err)
	require.NoError(t, db.Close())
	withoutCache, err := EnsureDeepFactsInRoot(ctx, root, []string{path}, nil, 1)
	require.NoError(t, err)
	require.NotEmpty(t, withoutCache.NewFacts)
	failed, err := EnsureDeepFactsInRoot(ctx, root, []string{path}, db, 1)
	require.ErrorContains(t, err, "load deep cache for sample.ts")
	require.Nil(t, failed)
}

func TestDeepCorruptRetractionRecoveryPreservesFactsWhenStoreIsUnreadable(t *testing.T) {
	root := t.TempDir()
	db, err := store.NewLocalStore(filepath.Join(t.TempDir(), "world.db"))
	require.NoError(t, err)
	kernel, err := core.NewRealKernelWithWorkspace(root)
	require.NoError(t, err)
	kept := types.Fact{Predicate: "code_defines", Args: []any{"retained.ts", "retained.good", core.MangleAtom("/function"), int64(1), int64(1)}}
	require.NoError(t, kernel.Assert(kept))
	require.NoError(t, db.Close())
	err = ApplyDeepResult(kernel, db, &DeepResult{corruptPrior: true})
	require.ErrorContains(t, err, "deep scan recovery cannot verify")
	facts, err := kernel.Query("code_defines")
	require.NoError(t, err)
	require.Len(t, facts, 1)
	require.Equal(t, "retained.good", types.ExtractString(facts[0].Args[1]))
}

func deepDefinitionNames(facts []store.WorldFactInput) []string {
	var names []string
	for _, row := range facts {
		if row.Predicate == "code_defines" {
			names = append(names, types.ExtractString(row.Args[1]))
		}
	}
	slices.Sort(names)
	return names
}
