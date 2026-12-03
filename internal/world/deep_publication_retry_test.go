package world

import (
	"path/filepath"
	"testing"

	"codenerd/internal/core"
	"codenerd/internal/store"
	"codenerd/internal/types"

	"github.com/stretchr/testify/require"
)

// The real transaction rejects this malformed retraction before mutating the
// kernel. The wrapper injects only that rejected operation at the boundary.
type rejectingDeepKernel struct{ *core.RealKernel }

func (k rejectingDeepKernel) Transaction() types.KernelTransaction {
	tx := k.RealKernel.Transaction()
	tx.RetractFact(types.Fact{Predicate: "code_defines"})
	return tx
}

func TestDeepKernelFailureRetainsExactRetractionsAcrossReopen(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	const file = "sample.ts"
	dbPath := filepath.Join(t.TempDir(), "world.db")
	db, err := store.NewLocalStore(dbPath)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	kernel, err := core.NewRealKernelWithWorkspace(root)
	require.NoError(t, err)

	writeWorkspaceFile(t, root, file, "export function first() { return 1; }\n")
	first, err := EnsureDeepFactsInRoot(ctx, root, []string{file}, db, 1)
	require.NoError(t, err)
	require.NoError(t, ApplyDeepResult(kernel, db, first))
	writeWorkspaceFile(t, root, file, "export function second() { return 2; }\n")
	second, err := EnsureDeepFactsInRoot(ctx, root, []string{file}, db, 1)
	require.NoError(t, err)
	require.ErrorContains(t, ApplyDeepResult(rejectingDeepKernel{kernel}, db, second), "has no args")
	findCompiledDefinition(t, kernel, file, "sample.first", 1)
	findCompiledDefinition(t, kernel, file, "sample.second", 0)
	rows, _, err := db.LoadWorldFactsForFile(file, "deep")
	require.NoError(t, err)
	require.Equal(t, []string{"sample.second"}, deepDefinitionNames(rows))

	require.NoError(t, db.Close())
	db, err = store.NewLocalStore(dbPath)
	require.NoError(t, err)
	retry, err := EnsureDeepFactsInRoot(ctx, root, []string{file}, db, 1)
	require.NoError(t, err)
	require.Zero(t, retry.FilesParsed)
	require.NoError(t, ApplyDeepResult(kernel, db, retry))
	findCompiledDefinition(t, kernel, file, "sample.first", 0)
	findCompiledDefinition(t, kernel, file, "sample.second", 1)
}

func TestDeepKernelRetrySameResultAndRejectSupersededGeneration(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	db, err := store.NewLocalStore(filepath.Join(t.TempDir(), "world.db"))
	require.NoError(t, err)
	defer db.Close()
	kernel, err := core.NewRealKernelWithWorkspace(root)
	require.NoError(t, err)
	const file = "sample.ts"
	prepare := func(name string) *DeepResult {
		t.Helper()
		writeWorkspaceFile(t, root, file, "export function "+name+"() { return 1; }\n")
		result, err := EnsureDeepFactsInRoot(ctx, root, []string{file}, db, 1)
		require.NoError(t, err)
		return result
	}
	initial := prepare("initial")
	require.NoError(t, ApplyDeepResult(kernel, db, initial))
	same := prepare("same")
	require.ErrorContains(t, ApplyDeepResult(rejectingDeepKernel{kernel}, db, same), "has no args")
	require.NoError(t, ApplyDeepResult(kernel, db, same))
	findCompiledDefinition(t, kernel, file, "sample.initial", 0)
	findCompiledDefinition(t, kernel, file, "sample.same", 1)
	pending, _, _, err := db.LoadDeepRetractions(file)
	require.NoError(t, err)
	require.Empty(t, pending)

	stale := prepare("superseded")
	newest := prepare("newest")
	require.ErrorContains(t, ApplyDeepResult(kernel, db, stale), "superseded")
	findCompiledDefinition(t, kernel, file, "sample.same", 1)
	require.NoError(t, ApplyDeepResult(kernel, db, newest))
	findCompiledDefinition(t, kernel, file, "sample.same", 0)
	findCompiledDefinition(t, kernel, file, "sample.superseded", 0)
	findCompiledDefinition(t, kernel, file, "sample.newest", 1)
	require.ErrorContains(t, ApplyDeepResult(kernel, db, stale), "superseded")
	findCompiledDefinition(t, kernel, file, "sample.newest", 1)
}
