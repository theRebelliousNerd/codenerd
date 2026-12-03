package core

import (
	"errors"
	"testing"
)

func assertGraphReadFailure(t *testing.T, k *RealKernel, query string, cause error) {
	t.Helper()
	if rows, err := k.Query(query); len(rows) != 0 || !errors.Is(err, cause) {
		t.Errorf("Query(%s) = %v, %v; want no rows and %v", query, rows, err, cause)
	}
	calls := 0
	err := k.QueryCallback(query, func(Fact) error {
		calls++
		return nil
	})
	if calls != 0 || !errors.Is(err, cause) {
		t.Errorf("QueryCallback(%s) = %d callbacks, %v; want no callbacks and %v", query, calls, err, cause)
	}
}

func TestGraphQueryDirectReadPreservesAdapterError(t *testing.T) {
	k := setupMockKernel(t)
	vs := NewVirtualStore(nil)
	k.SetVirtualStore(vs)
	query := `query_graph("links", "fixture", R)`
	if rows, err := k.Query(query); err != nil || len(rows) != 0 {
		t.Fatalf("optional graph adapter: Query = %v, %v", rows, err)
	}

	cause := errors.New("graph backend read failure")
	vs.SetGraphQuery(&mockGraphQuery{err: cause})
	assertGraphReadFailure(t, k, query, cause)

	vs.SetGraphQuery(&mockGraphQuery{result: []string{"observed"}})
	if rows, err := k.Query(query); err != nil || len(rows) != 1 || rows[0].Args[2] != `["observed"]` {
		t.Fatalf("successful read after adapter failure: Query = %v, %v", rows, err)
	}
}

func TestGraphQueryEvaluationFailureDoesNotPublishDerivedFacts(t *testing.T) {
	k := setupMockKernel(t)
	vs := NewVirtualStore(nil)
	k.SetVirtualStore(vs)
	k.AppendPolicy(`
		Decl observed_graph_value(Value) bound [/string].
		Decl missing_graph_witness(Witness) bound [/string].
		observed_graph_value(R) :- query_graph("links", "fixture", R).
		missing_graph_witness("missing") :- !observed_graph_value("observed").
	`)
	vs.SetGraphQuery(&mockGraphQuery{result: "observed"})
	if rows, err := k.Query("observed_graph_value"); err != nil || len(rows) != 1 || rows[0].Args[0] != "observed" {
		t.Fatalf("positive rule did not observe graph adapter: %v, %v", rows, err)
	}

	cause := errors.New("graph backend interrupted evaluation")
	vs.SetGraphQuery(&mockGraphQuery{err: cause})
	// The previous fixpoint has a cached external row. A direct read uses
	// the live adapter even before the next evaluation refreshes the rules.
	assertGraphReadFailure(t, k, `query_graph("links", "fixture", R)`, cause)
	if err := k.Evaluate(); !errors.Is(err, cause) {
		t.Errorf("Evaluate = %v; want %v", err, cause)
	}
	assertGraphReadFailure(t, k, "observed_graph_value", cause)
	assertGraphReadFailure(t, k, "missing_graph_witness", cause)
	if all, err := k.QueryAll(); all != nil || !errors.Is(err, cause) {
		t.Errorf("QueryAll exposed %d predicates after failed evaluation: %v", len(all), err)
	}

	vs.SetGraphQuery(&mockGraphQuery{result: "observed"})
	if rows, err := k.Query("observed_graph_value"); err != nil || len(rows) != 1 || rows[0].Args[0] != "observed" {
		t.Fatalf("repaired adapter did not recover rule evaluation: %v, %v", rows, err)
	}
	if rows, err := k.Query("missing_graph_witness"); err != nil || len(rows) != 0 {
		t.Fatalf("repaired evaluation retained unsupported negative conclusion: %v, %v", rows, err)
	}
}
