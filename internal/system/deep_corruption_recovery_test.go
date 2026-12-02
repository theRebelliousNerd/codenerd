package system

import (
	"os"
	"path/filepath"
	"testing"

	"codenerd/internal/core"
	"codenerd/internal/store"
)

func TestHolographicDeepRefreshWithholdsUncorroboratedCallFacts(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "probe.go")
	other := filepath.Join(root, "other.go")
	if err := os.WriteFile(path, []byte("package sample\nfunc caller() { old() }\nfunc old() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(other, []byte("package sample\nfunc intact() { target() }\nfunc target() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	db, err := store.NewLocalStore(filepath.Join(t.TempDir(), "deep.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	k, err := core.NewRealKernelWithWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}
	scope := NewHolographicCodeScope(root, k, db, 1)
	if err := scope.ensureDeepFacts(t.Context(), []string{path, other}); err != nil {
		t.Fatal(err)
	}

	assertCount := func(query string, want int) {
		t.Helper()
		facts, err := k.Query(query)
		if err != nil || len(facts) != want {
			t.Errorf("query %q returned %v (%v), want %d rows", query, facts, err, want)
		}
	}
	const oldCall = `code_calls("sample.caller", "sample.old")`
	const intactCall = `code_calls("sample.intact", "sample.target")`
	assertCount(oldCall, 1)
	assertCount(intactCall, 1)
	if err := db.ReplaceWorldFactsForFile("cache-only.go", "deep", "cache-only", []store.WorldFactInput{
		{Predicate: "code_calls", Args: []any{"cached.caller", "cached.target"}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.GetDB().Exec(`UPDATE world_facts SET args=X'FF' WHERE rowid IN
		(SELECT rowid FROM world_facts WHERE path='probe.go' AND depth='deep' AND predicate='code_calls' LIMIT 1)`); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("package sample\nfunc caller() { freshCall() }\nfunc freshCall() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := scope.ensureDeepFacts(t.Context(), []string{path}); err != nil {
		t.Fatal(err)
	}
	assertCount(`code_calls("sample.caller", "sample.freshCall")`, 1)
	assertCount(oldCall, 0)
	assertCount(intactCall, 1)
	assertCount(`code_calls("cached.caller", "cached.target")`, 0)
}
