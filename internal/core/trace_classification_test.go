package core

import (
	"context"
	"errors"
	"testing"

	"codeberg.org/TauCeti/mangle-go/factstore"

	"codenerd/internal/mangle"
)

func newTracedKernel(t *testing.T, program string, facts []Fact) *RealKernel {
	t.Helper()

	k := &RealKernel{
		factIndex:   newEDBIndex(),
		store:       factstore.NewSimpleInMemoryStore(),
		policyDirty: true,
	}
	k.schemas = program
	for _, f := range facts {
		k.storeFactLocked(k.canonFact(f), f)
	}

	// Installing clauses does not run the fixpoint; without this every derived
	// predicate reads empty and the test passes for the wrong reason.
	if err := k.evaluate(); err != nil {
		t.Fatalf("evaluate: %v", err)
	}
	return k
}

const traceSchema = `
Decl base_thing(Name) bound [/string].
Decl derived_thing(Name) bound [/string].
derived_thing(N) :- base_thing(N).
`

func mustTraceRoot(t *testing.T, k *RealKernel, query string) *mangle.DerivationNode {
	t.Helper()
	trace, err := k.TraceQuery(t.Context(), query)
	if err != nil {
		t.Fatalf("TraceQuery(%s): %v", query, err)
	}
	if len(trace.RootNodes) != 1 {
		t.Fatalf("TraceQuery(%s) has %d roots, want one", query, len(trace.RootNodes))
	}
	return trace.RootNodes[0]
}

func TestTraceQuery_UsesExactJoinAndFiredRule(t *testing.T) {
	const program = `
Decl source(A, B) bound [/string, /string].
Decl target(B, C) bound [/string, /string].
Decl alternate(A, C) bound [/string, /string].
Decl allowed(C) bound [/string].
Decl result(A, C) bound [/string, /string].
result(A, C) :- source(A, B), target(B, C).
result(A, C) :- alternate(A, C), allowed(C).
`
	k := newTracedKernel(t, program, []Fact{
		{Predicate: "source", Args: []any{"a", "join"}},
		{Predicate: "source", Args: []any{"a", "wrong"}},
		{Predicate: "target", Args: []any{"join", "out"}},
		{Predicate: "target", Args: []any{"a", "out"}},
		{Predicate: "target", Args: []any{"wrong", "different"}},
		{Predicate: "alternate", Args: []any{"a", "out"}},
	})
	root := mustTraceRoot(t, k, `result("a", "out")`)
	if root.Source != mangle.SourceIDB || len(root.Children) != 2 {
		t.Fatalf("expected one rule firing with two premises, got %+v", root)
	}
	for i, want := range []string{`source("a", "join").`, `target("join", "out").`} {
		if got := root.Children[i].Fact.String(); got != want || root.Children[i].Source != mangle.SourceEDB {
			t.Errorf("premise %d = %s (%s), want %s (EDB)", i, got, root.Children[i].Source, want)
		}
	}
}

func TestTraceQuery_DistinguishesTypedRowsAndActualBaseFacts(t *testing.T) {
	const program = `
Decl source(X) bound [ /any ].
Decl mixed(X) bound [ /any ].
source("/same").
mixed(/same).
mixed(X) :- source(X).
`
	k := newTracedKernel(t, program, nil)
	base := mustTraceRoot(t, k, "mixed(/same)")
	derived := mustTraceRoot(t, k, `mixed("/same")`)
	if base.Source != mangle.SourceEDB || len(base.Children) != 0 {
		t.Errorf("program fact should have a base proof, got %+v", base)
	}
	if derived.Source != mangle.SourceIDB || len(derived.Children) != 1 || derived.Children[0].Fact.Predicate != "source" {
		t.Errorf("derived string row should have a recorded witness, got %+v", derived)
	}
}

func TestTraceQuery_StagedFactCannotExplainPreviousFixpoint(t *testing.T) {
	const program = traceSchema + `
Decl alternate(Name) bound [/string].
derived_thing(N) :- alternate(N).
`
	k := newTracedKernel(t, program, []Fact{{Predicate: "base_thing", Args: []any{"alpha"}}})
	before := mustTraceRoot(t, k, `derived_thing("alpha")`)
	if before.Source != mangle.SourceIDB {
		t.Fatalf("expected an initial proof, got %+v", before)
	}
	if err := k.AssertWithoutEval(Fact{Predicate: "alternate", Args: []any{"alpha"}}); err != nil {
		t.Fatal(err)
	}
	pending := mustTraceRoot(t, k, `derived_thing("alpha")`)
	if pending.Source != mangle.SourceUnknown || !pending.Partial || len(pending.Children) != 0 {
		t.Fatalf("staged EDB mixed with a previous result, got %+v", pending)
	}
	if err := k.EvaluatePending(); err != nil {
		t.Fatal(err)
	}
	after := mustTraceRoot(t, k, `derived_thing("alpha")`)
	if len(after.Children) != 1 || after.Children[0].Fact.Predicate != "alternate" {
		t.Errorf("expected the new proof from the current fixpoint, got %+v", after)
	}
}

func TestTraceQuery_ZeroArityHeadAndCancellation(t *testing.T) {
	const program = `
Decl forbidden(Path) bound [/string].
Decl protected() bound [].
Decl protected_with_wildcard() bound [].
protected() :- forbidden(Path).
protected_with_wildcard() :- forbidden(_).
`
	k := newTracedKernel(t, program, []Fact{
		{Predicate: "forbidden", Args: []any{"a.json"}},
		{Predicate: "forbidden", Args: []any{"b.json"}},
	})
	root := mustTraceRoot(t, k, "protected()")
	if root.Source != mangle.SourceIDB || len(root.Children) != 1 || root.Children[0].Fact.Predicate != "forbidden" {
		t.Errorf("expected one recorded firing of the existence rule, got %+v", root)
	}
	wildcard := mustTraceRoot(t, k, "protected_with_wildcard()")
	if wildcard.Source != mangle.SourceIDB || !wildcard.Partial || len(wildcard.Children) != 0 {
		t.Errorf("recorder cannot recover this wildcard binding, got %+v", wildcard)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := k.TraceQuery(ctx, "protected()"); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled trace returned %v", err)
	}
}

func TestTraceQuery_LiveExternalResultKeepsUnknownSupport(t *testing.T) {
	k, ls := diffBoot(t)
	diffStoreLive(t, ls, "trace_live", "a")
	rows, err := k.Query("query_learned(P, A)")
	if err != nil || len(rows) != 1 {
		t.Fatalf("expected a live row, got %v, %v", rows, err)
	}
	// A matching cached row is not evidence that the live result came from
	// that row. The active provider superseded the cache.
	diffPlantStored(t, k, rows...)
	root := mustTraceRoot(t, k, "query_learned(P, A)")
	if root.Source != mangle.SourceUnknown || !root.Partial || len(root.Children) != 0 {
		t.Fatalf("external result should report unavailable support, got %+v", root)
	}
}

func TestTraceQuery_RepeatedVariableMatchesTypedDiagonal(t *testing.T) {
	const program = `
Decl pair(X,Y) bound [/any, /any].
pair(/same, /same).
pair("/same", /same).
pair(/same, /other).
`
	k := newTracedKernel(t, program, nil)
	for _, query := range []string{"pair(X, X)", "? pair(X, X)."} {
		rows, err := k.Query(query)
		if err != nil || len(rows) != 1 {
			t.Errorf("Query(%q) = %v, %v, want one diagonal row", query, rows, err)
		}
		rows, err = diffCollect(t, k, query)
		if err != nil || len(rows) != 1 {
			t.Errorf("QueryCallback(%q) = %v, %v, want one diagonal row", query, rows, err)
		}
		root := mustTraceRoot(t, k, query)
		if root.FactText != "pair(/same,/same)." {
			t.Errorf("trace selected %s, want the typed diagonal", root.FactText)
		}
	}
	rows, err := k.Query("pair(_, _)")
	if err != nil || len(rows) != 3 {
		t.Errorf("anonymous wildcards = %v, %v, want all rows", rows, err)
	}
}
