package core

import (
	"path/filepath"
	"testing"

	"codenerd/internal/store"
	"codenerd/internal/types"
)

func TestWorldSQLiteHydrationPreservesExplicitDeepNameAndString(t *testing.T) {
	const (
		predicate = "cached_literal_identity"
		value     = "/catalog/scope/item"
		timestamp = int64(1786773933859876776)
	)
	name := Fact{Predicate: predicate, Args: []any{types.MangleAtom(value), timestamp}}
	text := Fact{Predicate: predicate, Args: []any{types.MangleString(value), timestamp}}
	inferredText := Fact{Predicate: predicate, Args: []any{value, timestamp}}
	for _, tc := range []struct {
		label   string
		text    Fact
		retract Fact
		kept    string
	}{
		{"remove the string", text, text, "cached_literal_identity(/catalog/scope/item, 1786773933859876776)"},
		{"remove the name", text, name, `cached_literal_identity("/catalog/scope/item", 1786773933859876776)`},
		{"remove the name beside an inferred string", inferredText, name, `cached_literal_identity("/catalog/scope/item", 1786773933859876776)`},
	} {
		t.Run(tc.label, func(t *testing.T) {
			dbPath := filepath.Join(t.TempDir(), "knowledge.db")
			db, err := store.NewLocalStore(dbPath)
			if err != nil {
				t.Fatal(err)
			}
			facts := []store.WorldFactInput{
				{Predicate: name.Predicate, Args: name.Args},
				{Predicate: tc.text.Predicate, Args: tc.text.Args},
			}
			writeErr := db.ReplaceWorldFactsForFile("input.mg", "fast", "fp", facts)
			closeErr := db.Close()
			if writeErr != nil || closeErr != nil {
				t.Fatalf("write cache: %v; close: %v", writeErr, closeErr)
			}

			db, err = store.NewLocalStore(dbPath)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			cached, err := db.LoadAllWorldFacts("fast")
			if err != nil || len(cached) != 2 {
				t.Fatalf("reopened cache = %+v, %v", cached, err)
			}
			rows := make([]Fact, 0, len(cached))
			for _, row := range cached {
				rows = append(rows, Fact{Predicate: row.Predicate, Args: row.Args})
			}
			k := newRealKernelBase()
			k.AppendSchema("Decl cached_literal_identity(Value, Stamp) bound [/any, /number].")
			if err := k.Evaluate(); err != nil {
				t.Fatal(err)
			}
			// Cortex boot hands decoded store arguments to LoadFacts unchanged.
			if err := k.LoadFacts(rows); err != nil {
				t.Fatal(err)
			}
			for _, q := range []string{
				"cached_literal_identity(/catalog/scope/item, 1786773933859876776)",
				`cached_literal_identity("/catalog/scope/item", 1786773933859876776)`,
			} {
				if matches, err := k.Query(q); err != nil || len(matches) != 1 {
					t.Fatalf("hydrated query %q returned %+v, %v; want exactly one", q, matches, err)
				}
			}
			if err := k.RetractExactFact(tc.retract); err != nil {
				t.Fatal(err)
			}
			if kept, err := k.Query(tc.kept); err != nil || len(kept) != 1 {
				t.Fatalf("exact retraction lost the typed sibling: %+v, %v", kept, err)
			}
			if matches, err := k.Query(predicate); err != nil || len(matches) != 1 {
				t.Fatalf("after retract, got %+v, %v; want exactly one remaining fact", matches, err)
			}
		})
	}
}
