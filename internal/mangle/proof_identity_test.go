package mangle

import (
	"context"
	"errors"
	"testing"

	"codeberg.org/TauCeti/mangle-go/ast"
	"codeberg.org/TauCeti/mangle-go/factstore"
	"codeberg.org/TauCeti/mangle-go/provenance"
	"codeberg.org/TauCeti/mangle-go/unionfind"
)

func TestTypedRows_QueryAndProofDoNotConflateIntWithFloat(t *testing.T) {
	cfg := DefaultConfig()
	cfg.AutoEval = false
	eng, err := NewEngine(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.LoadSchemaString(`
Decl source_float(N) bound [/float64].
Decl typed_mix(N) bound [/number] bound [/float64].
Decl mixed_pair(A, B) bound [/number, /float64].
typed_mix(N) :- source_float(N).
`); err != nil {
		t.Fatal(err)
	}
	if err := eng.AddFacts([]Fact{
		{Predicate: "typed_mix", Args: []any{int64(0)}},
		{Predicate: "source_float", Args: []any{float64(0)}},
		{Predicate: "mixed_pair", Args: []any{int64(0), float64(0)}},
	}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	rows, err := eng.Query(ctx, "typed_mix(X)")
	if err != nil || len(rows.Bindings) != 2 {
		t.Fatalf("typed query lost a same-spelling row: %v, %v", rows, err)
	}
	for _, query := range []string{"typed_mix(0)", "typed_mix(0.0)"} {
		rows, err := eng.Query(ctx, query)
		if err != nil || len(rows.Bindings) != 1 {
			t.Fatalf("typed constant %s did not select exactly one row: %v, %v", query, rows, err)
		}
	}
	pairs, err := eng.Query(ctx, "mixed_pair(X, X)")
	if err != nil || len(pairs.Bindings) != 0 {
		t.Fatalf("repeated variable matched different types: %v, %v", pairs, err)
	}
	if err := eng.Evaluate(); err != nil {
		t.Fatal(err)
	}
	trace := traceProof(t, eng, "typed_mix(X)")
	if len(trace.RootNodes) != 2 {
		t.Fatalf("typed trace dropped a row:\n%s", trace.RenderASCII())
	}
	for _, root := range trace.RootNodes {
		switch root.Fact.Args[0].(type) {
		case int64:
			if root.Source != SourceEDB || root.FactText != "typed_mix(0)." {
				t.Errorf("int base fact was misclassified: %#v", root)
			}
		case float64:
			if root.Source != SourceIDB || root.FactText != "typed_mix(0.0)." {
				t.Errorf("same-spelling float inherited base provenance: %#v", root)
			}
		default:
			t.Errorf("unexpected argument %T", root.Fact.Args[0])
		}
	}
	if err := eng.ReplaceControlFacts(nil, "source_float"); err != nil {
		t.Fatal(err)
	}
	rows, err = eng.Query(ctx, "typed_mix(X)")
	if err != nil || len(rows.Bindings) != 1 || rows.Bindings[0]["X"] != int64(0) {
		t.Fatalf("a same-spelling assertion retained a retracted conclusion: %v, %v", rows, err)
	}
}

func TestBuildRecordedTraceProof_RejectsSameHashPremiseSubstitution(t *testing.T) {
	integer := ast.NewAtom("typed_input", ast.Number(0))
	floating := ast.NewAtom("typed_input", ast.Float64(0))
	if integer.Hash() != floating.Hash() || integer.Equals(floating) {
		t.Fatal("fixture requires two distinct same-hash atoms")
	}
	goal := ast.NewAtom("typed_result")
	rule := ast.NewClause(goal, []ast.Term{integer, floating})
	recorder := provenance.NewMemoryRecorder()
	recorder.RuleFired(rule, goal, unionfind.New(), []ast.Atom{integer, floating})
	store := factstore.NewSimpleInMemoryStore()
	for _, atom := range []ast.Atom{integer, floating, goal} {
		store.Add(atom)
	}
	if _, err := BuildRecordedTraceProof(recorder, store, goal, provenance.Options{MaxProofs: 1}); !errors.Is(err, provenance.ErrNoProof) {
		t.Fatalf("an ambiguous hash was accepted as typed evidence: %v", err)
	}
}
