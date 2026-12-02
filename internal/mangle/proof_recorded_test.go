package mangle

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestProofTreeRecorded_UsesGroundWitnessesAndInvalidatesCache(t *testing.T) {
	cfg := DefaultConfig()
	cfg.AutoEval = false
	eng, err := NewEngine(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.LoadSchemaString(`
Decl catalog_display(Item, Label, Key) bound [/string, /string, /string].
Decl catalog_choice(Color, Key) bound [/string, /string].
Decl catalog_hidden(Item, Color) bound [/string, /string].
Decl catalog_manual(Item, Label, Key) bound [/string, /string, /string].
Decl catalog_approved(Key) bound [/string].
Decl catalog_result(Item, Label) bound [/string, /string].
catalog_result(I, L) :- catalog_display(I, L, K), catalog_choice(C, K), !catalog_hidden(I, C).
catalog_result(I, L) :- catalog_manual(I, L, K), catalog_approved(K).
`); err != nil {
		t.Fatal(err)
	}
	if err := eng.AddFacts([]Fact{
		{Predicate: "catalog_display", Args: []any{"item", "shown", "join"}},
		{Predicate: "catalog_choice", Args: []any{"red", "join"}},
		{Predicate: "catalog_choice", Args: []any{"blue", "unrelated"}},
		{Predicate: "catalog_hidden", Args: []any{"item", "blue"}},
		{Predicate: "catalog_manual", Args: []any{"item", "discard", "unapproved"}},
	}); err != nil {
		t.Fatal(err)
	}
	tracer := NewProofTreeTracer(eng)
	const query = "catalog_result(_, _)"
	trace, err := tracer.TraceQuery(context.Background(), query)
	if err != nil {
		t.Fatal(err)
	}
	if len(trace.RootNodes) != 1 || len(trace.AllNodes) != 4 {
		t.Fatalf("expected one root and three witnesses:\n%s", trace.RenderASCII())
	}
	root := trace.RootNodes[0]
	if root.Fact.Args[0] != "item" || root.Fact.Args[1] != "shown" || root.Partial || root.Source != SourceIDB {
		t.Fatalf("expected a complete ground root, got %#v", root)
	}
	if !strings.Contains(root.RuleText, "catalog_display") || strings.Contains(root.RuleText, "catalog_manual") {
		t.Fatalf("incorrect rule %q", root.RuleText)
	}
	if child := root.Children[1]; child.Source != SourceEDB || child.Fact.Predicate != "catalog_choice" || child.Fact.Args[0] != "red" {
		t.Errorf("missing nonleading join witness: %#v", child)
	}
	if child := root.Children[2]; child.Source != SourceAbsence || child.Fact.Predicate != "catalog_hidden" || child.Fact.Args[1] != "red" {
		t.Errorf("incorrect absence witness: %#v", child)
	}
	if err := eng.AddFact("catalog_hidden", "item", "red"); err != nil {
		t.Fatal(err)
	}
	trace, err = tracer.TraceQuery(context.Background(), query)
	if err != nil {
		t.Fatal(err)
	}
	if len(trace.RootNodes) != 0 {
		t.Fatalf("trace survived changed premise:\n%s", trace.RenderASCII())
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := tracer.TraceQuery(ctx, query); !errors.Is(err, context.Canceled) {
		t.Fatalf("cached query with canceled context: %v", err)
	}
}

func TestProofTreeRecorded_LeavesDeferredWitnessUnknown(t *testing.T) {
	schema := `
Decl lookup_source(Value) bound [/string].
Decl lookup_answer(Value) descr [mode('-'), deferred()] bound [/string].
lookup_answer(V) :- lookup_source(V).
`
	trace := traceProof(t, proofLimitEngine(t, schema, "lookup_source", "present"), "lookup_answer(_)")
	root := trace.RootNodes[0]
	if root.Fact.Args[0] != "present" || root.Source != SourceUnknown || !root.Partial || len(root.Children) != 0 {
		t.Fatalf("unrecorded deferred answer was attributed to a source:\n%s", trace.RenderASCII())
	}
}

func TestProofTreeRecorded_RecordsOnlyRelevantPredicates(t *testing.T) {
	cfg := DefaultConfig()
	cfg.AutoEval = false
	cfg.DerivedFactsLimit = 2
	eng, err := NewEngine(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.LoadSchemaString(`
Decl relevant_input(N) bound [/number].
Decl relevant_result(N) bound [/number].
Decl unrelated_input(N) bound [/number].
Decl unrelated_result(N) bound [/number].
relevant_result(N) :- relevant_input(N).
unrelated_result(N) :- unrelated_input(N).
`); err != nil {
		t.Fatal(err)
	}
	if err := eng.AddFacts([]Fact{
		{Predicate: "relevant_input", Args: []any{1}},
		{Predicate: "unrelated_input", Args: []any{1}},
		{Predicate: "unrelated_input", Args: []any{2}},
		{Predicate: "unrelated_input", Args: []any{3}},
	}); err != nil {
		t.Fatal(err)
	}
	trace := traceProof(t, eng, "relevant_result(X)")
	if len(trace.AllNodes) != 2 || trace.RootNodes[0].Partial {
		t.Fatalf("missing relevant witness:\n%s", trace.RenderASCII())
	}
	if err := eng.Evaluate(); err == nil {
		t.Fatal("control: full evaluation unexpectedly fit within the gas limit")
	}
}
