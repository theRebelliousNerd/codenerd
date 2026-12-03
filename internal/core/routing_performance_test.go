package core

import (
	"strconv"
	"testing"
	"time"
)

// TestRoutingPerformanceContract measures steady-state reads of a synthetic
// spreading-activation policy. The chat contract exercises intent transduction.
func TestRoutingPerformanceContract(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping performance test in short mode")
	}

	kernel, err := NewRealKernel()
	if err != nil {
		t.Fatalf("Failed to create kernel: %v", err)
	}

	// Create a dummy policy and schemas for the test
	schemas := `Decl file_topology(Path, Hash, Language, LastModified, IsTestFile).
Decl dependency_link(CallerID, CalleeID, ImportPath).
Decl activation(Fact, Score).
Decl context_atom(Fact).
`
	policy := `
activation(Fact, 100) :- file_topology(Fact, _, _, _, _).
activation(FileB, 50) :- activation(FileA, Score), Score > 40, dependency_link(FileA, FileB, _).
context_atom(Fact) :- activation(Fact, Score), Score > 30.
`

	// Replace the kernel's program with the minimal test program. Direct
	// field assignment is used to swap the full constitution for a small
	// test program; mark policyDirty so the next evaluation rebuilds the
	// programInfo instead of reusing the cached constitution.
	kernel.mu.Lock()
	kernel.schemas = schemas
	kernel.policy = policy
	kernel.policyDirty = true
	kernel.mu.Unlock()

	const fileCount = 5000
	facts := make([]Fact, 0, fileCount+2)
	want := make(map[string]bool, fileCount+1)
	for i := range fileCount {
		path := "path/to/file_" + strconv.Itoa(i) + ".go"
		want[path] = true
		facts = append(facts, Fact{
			Predicate: "file_topology",
			Args:      []any{path, "hash", "/go", int64(1), false},
		})
	}
	// Only the first edge starts at an active file. Its destination must
	// appear even though it has no file_topology fact of its own.
	const linked = "path/to/linked.go"
	facts = append(facts,
		Fact{Predicate: "dependency_link", Args: []any{"path/to/file_0.go", linked, "dep"}},
		Fact{Predicate: "dependency_link", Args: []any{"path/to/unseen.go", "path/to/unrelated.go", "dep"}},
	)
	want[linked] = true

	err = kernel.LoadFacts(facts)
	if err != nil {
		t.Fatalf("Failed to load facts: %v", err)
	}

	// LoadFacts on an initialized kernel is now lazy (deferred) to avoid
	// O(N^2) fixpoints during incremental scans. The heavy evaluation is
	// deferred to the next Query via ensureEvaluated. To measure steady-
	// state Query latency (the performance contract), ensure the kernel is
	// evaluated before starting the timer. A warm-up Query triggers the
	// deferred fixpoint; the timed Query then measures pure read cost.
	if _, err := kernel.Query("context_atom"); err != nil {
		t.Fatalf("warm-up Query failed: %v", err)
	}

	// Measure Spreading Activation Performance (steady-state, no dirty)
	start := time.Now()
	results, err := kernel.Query("context_atom(Fact)")
	duration := time.Since(start)
	if err != nil {
		t.Fatalf("Query failed: %v", err)
	}

	if len(results) != len(want) {
		t.Fatalf("got %d context atoms, want %d including the dependency reached from file_0.go", len(results), len(want))
	}
	for _, result := range results {
		if result.Predicate != "context_atom" || len(result.Args) != 1 {
			t.Fatalf("malformed context atom: %+v", result)
		}
		path, ok := result.Args[0].(string)
		if !ok || !want[path] {
			t.Fatalf("unexpected or duplicate context atom: %+v", result)
		}
		delete(want, path)
	}
	t.Logf("read %d context atoms in %v", len(results), duration)
	if duration >= 50*time.Millisecond {
		t.Errorf("steady-state context_atom query took %v, want < 50ms", duration)
	}
}
