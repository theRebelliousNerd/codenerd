package core

import (
	"strings"
	"testing"

	"codenerd/internal/store"
	"codenerd/internal/types"
)

type graphArgumentWitness struct {
	backend types.GraphQuery
	inputs  []any
}

func (g *graphArgumentWitness) QueryGraph(queryType string, params map[string]any) (any, error) {
	g.inputs = append(g.inputs, params["arg"])
	return g.backend.QueryGraph(queryType, params)
}

func TestGraphQueryRequiresBoundParams(t *testing.T) {
	db, err := store.NewLocalStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.StoreLink("Params", "related_to", "actual-neighbor", 1, nil); err != nil {
		t.Fatal(err)
	}

	k := setupMockKernel(t)
	witness := &graphArgumentWitness{backend: store.NewLocalStoreGraphAdapter(db)}
	vs := NewVirtualStore(nil)
	vs.SetGraphQuery(witness)
	k.SetVirtualStore(vs)
	for _, tc := range []struct {
		query string
		rows  int
	}{
		{`query_graph("links", "Params", R)`, 1},
		{`query_graph("links", "Params", ["different"])`, 0},
		{`query_graph("path", "Params->actual-neighbor", /true)`, 1},
		{`query_graph("path", "Params->actual-neighbor", /false)`, 0},
	} {
		rows, err := k.Query(tc.query)
		if err != nil || len(rows) != tc.rows {
			t.Fatalf("Query(%s) = %v, %v", tc.query, rows, err)
		}
		if tc.query == `query_graph("links", "Params", R)` && rows[0].Args[2] != `["actual-neighbor"]` {
			t.Fatalf("bound call did not find stored neighbor: %v", rows)
		}
	}
	witness.inputs = nil
	for _, query := range []string{
		`query_graph("links", Params, R)`,
		`query_graph("links", Params, ["actual-neighbor"])`,
		`query_graph("links", Params, ["different"])`,
	} {
		rows, err := k.Query(query)
		if err == nil || !strings.Contains(err.Error(), "Params must be bound") || len(rows) != 0 {
			t.Errorf("unbound Query(%s) = %v, %v; want error and no facts", query, rows, err)
		}
		count := 0
		if err := k.QueryCallback(query, func(Fact) error { count++; return nil }); err == nil || count != 0 {
			t.Errorf("unbound QueryCallback(%s) = %d rows, %v", query, count, err)
		}
	}
	if len(witness.inputs) != 0 {
		t.Errorf("unbound direct queries reached SQLite with %v", witness.inputs)
	}

	witness.inputs = nil
	k.AppendPolicy(`
		Decl unbound_graph_result(Result) bound [/any].
		Decl unbound_graph_missing(Witness) bound [/string].
		unbound_graph_result(R) :- query_graph("links", Params, R).
		unbound_graph_missing("missing") :- !unbound_graph_result(["actual-neighbor"]).
	`)
	for _, query := range []string{"unbound_graph_result", "unbound_graph_missing"} {
		rows, err := k.Query(query)
		if err == nil || len(rows) != 0 || !strings.Contains(err.Error(), "bound") {
			t.Errorf("derived Query(%s) = %v, %v; want a binding error and no facts", query, rows, err)
		}
	}
	if len(witness.inputs) != 0 {
		t.Errorf("unbound rule reached SQLite with %v", witness.inputs)
	}
}

func TestGraphSuccessfulRuleAcceptsRealListAndBoolResults(t *testing.T) {
	db, err := store.NewLocalStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.StoreLink("Params", "related_to", "actual-neighbor", 1, nil); err != nil {
		t.Fatal(err)
	}
	k := setupMockKernel(t)
	vs := NewVirtualStore(nil)
	vs.SetGraphQuery(store.NewLocalStoreGraphAdapter(db))
	k.SetVirtualStore(vs)
	k.AppendPolicy(`
		Decl graph_input(Entity) bound [/string].
		Decl graph_list_hit().
		Decl graph_path_hit().
		Decl graph_clean_miss().
		graph_input("Params").
		graph_list_hit() :- graph_input(Entity), query_graph("links", Entity, ["actual-neighbor"]).
		graph_path_hit() :- query_graph("path", "Params->actual-neighbor", /true).
		graph_clean_miss() :- query_graph("path", "actual-neighbor->Params", /false).
	`)
	for _, result := range []string{"graph_list_hit", "graph_path_hit", "graph_clean_miss"} {
		if rows, err := k.Query(result); err != nil || len(rows) != 1 {
			t.Errorf("ground result rule %s = %v, %v; want exactly one fact", result, rows, err)
		}
	}
}
