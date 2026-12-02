package mangle

import (
	"context"
	"reflect"
	"testing"

	"codeberg.org/TauCeti/mangle-go/ast"
	"codeberg.org/TauCeti/mangle-go/factstore"
)

type queryCountingStore struct {
	factstore.ReadOnlyFactStore
	scans    map[string]int
	patterns map[string]ast.Atom
}

func (s queryCountingStore) GetFacts(query ast.Atom, yield func(ast.Atom) error) error {
	s.scans[query.Predicate.Symbol]++
	s.patterns[query.Predicate.Symbol] = query
	return s.ReadOnlyFactStore.GetFacts(query, yield)
}

func TestQueryFixpoint_UsesCompletedStore(t *testing.T) {
	cfg := DefaultConfig()
	cfg.AutoEval = false
	eng, err := NewEngine(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.LoadSchemaString(`
Decl input_row(Value) bound [/number].
Decl copied_row(Value) bound [/number].
Decl counted_rows(N) bound [/number].
Decl deferred_copy(Value) descr [mode("-"), deferred()] bound [/number].
copied_row(V) :- input_row(V).
counted_rows(N) :- input_row(_) |> do fn:group_by(), let N = fn:count().
deferred_copy(V) :- input_row(V).
`); err != nil {
		t.Fatal(err)
	}
	for _, value := range []int{2, 1} {
		if err := eng.AddFact("input_row", value); err != nil {
			t.Fatal(err)
		}
	}
	store := queryCountingStore{
		ReadOnlyFactStore: eng.queryContext.Store,
		scans:             make(map[string]int),
		patterns:          make(map[string]ast.Atom),
	}
	eng.queryContext.Store = store

	assertQuery := func(query string, want []map[string]any, premiseScans bool) {
		t.Helper()
		clear(store.scans)
		got, err := eng.Query(context.Background(), query)
		if err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		if !reflect.DeepEqual(got.Bindings, want) {
			t.Errorf("%s returned %#v, want %#v", query, got.Bindings, want)
		}
		if scanned := store.scans["input_row"]; (scanned > 0) != premiseScans {
			t.Errorf("%s scanned input_row %d times, want premise scan: %v", query, scanned, premiseScans)
		}
	}

	ordered := []map[string]any{{"V": int64(1)}, {"V": int64(2)}}
	assertQuery("copied_row(V)", ordered, true)
	assertQuery("counted_rows(N)", nil, true)
	if err := eng.Evaluate(); err != nil {
		t.Fatal(err)
	}
	assertQuery("copied_row(V)", ordered, false)
	assertQuery("copied_row(2)", []map[string]any{{}}, false)
	if arg := store.patterns["copied_row"].Args[0]; !arg.Equals(ast.Number(2)) {
		t.Errorf("store did not receive the bound query argument: %v", arg)
	}
	assertQuery("counted_rows(N)", []map[string]any{{"N": int64(2)}}, false)
	assertQuery("deferred_copy(V)", ordered, true)
}

func BenchmarkQueryCompletedFixpoint(b *testing.B) {
	cfg := DefaultConfig()
	cfg.AutoEval = false
	eng, err := NewEngine(cfg, nil)
	if err != nil {
		b.Fatal(err)
	}
	if err := eng.LoadSchemaString(`
Decl benchmark_input(N) bound [/number].
Decl benchmark_output(N) bound [/number].
benchmark_output(N) :- benchmark_input(N).
`); err != nil {
		b.Fatal(err)
	}
	facts := make([]Fact, 2048)
	for i := range facts {
		facts[i] = Fact{Predicate: "benchmark_input", Args: []any{i}}
	}
	if err := eng.AddFacts(facts); err != nil {
		b.Fatal(err)
	}
	if err := eng.Evaluate(); err != nil {
		b.Fatal(err)
	}
	for _, trial := range []struct {
		name, query string
		rows        int
	}{
		{"enumerate", "benchmark_output(N)", len(facts)},
		{"bound", "benchmark_output(1024)", 1},
	} {
		b.Run(trial.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				result, err := eng.Query(context.Background(), trial.query)
				if err != nil {
					b.Fatal(err)
				}
				if len(result.Bindings) != trial.rows {
					b.Fatalf("got %d rows, want %d", len(result.Bindings), trial.rows)
				}
			}
		})
	}
}
