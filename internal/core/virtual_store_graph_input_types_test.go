package core

import (
	"strings"
	"testing"
)

type graphTextInputWitness struct {
	calls [][2]string
}

func (g *graphTextInputWitness) QueryGraph(queryType string, params map[string]any) (any, error) {
	arg := params["arg"].(string)
	g.calls = append(g.calls, [2]string{queryType, arg})
	if queryType == "" || arg == "" {
		return "empty-key record", nil
	}
	return "text-key record", nil
}

func TestGraphQueryAcceptsOnlyBoundTextInputs(t *testing.T) {
	kernel := setupMockKernel(t)
	witness := &graphTextInputWitness{}
	virtual := NewVirtualStore(nil)
	virtual.SetGraphQuery(witness)
	kernel.SetVirtualStore(virtual)
	for _, tc := range []struct {
		query  string
		inputs [2]string
		result string
	}{
		{`query_graph("links", "", R)`, [2]string{"links", ""}, "empty-key record"},
		{`query_graph("", "fixture", R)`, [2]string{"", "fixture"}, "empty-key record"},
		{`query_graph(/links, /fixture, R)`, [2]string{"links", "fixture"}, "text-key record"},
		{`query_graph(b"links", b"fixture", R)`, [2]string{"links", "fixture"}, "text-key record"},
		{`query_graph("links", "/A\"B", R)`, [2]string{"links", `/A"B`}, "text-key record"},
	} {
		before := len(witness.calls)
		assertVirtualObservationText(t, kernel, tc.query, tc.result)
		if got := witness.calls[before:]; len(got) != 2 || got[0] != tc.inputs || got[1] != tc.inputs {
			t.Errorf("%s called the adapter with %v; want %v exactly twice", tc.query, got, tc.inputs)
		}
	}
	witness.calls = nil
	assertVirtualObservationText(t, kernel, `query_graph(Type, "fixture", R)`, "")
	for _, tc := range []struct{ query, message string }{
		{`query_graph(42, "fixture", R)`, "QueryType must be a string, name, or bytes"},
		{`query_graph("links", 42, R)`, "Params must be a string, name, or bytes"},
		{`query_graph("links", 1.5, R)`, "Params must be a string, name, or bytes"},
		{`query_graph("links", ["fixture"], R)`, "Params must be a string, name, or bytes"},
		{`query_graph("links", ["key":"fixture"], R)`, "Params must be a string, name, or bytes"},
		{`query_graph("links", ["key":Value], R)`, "Params must be bound"},
	} {
		rows, err := kernel.Query(tc.query)
		if len(rows) != 0 || err == nil || !strings.Contains(err.Error(), tc.message) {
			t.Errorf("Query(%s) = %v, %v; want %q and no facts", tc.query, rows, err, tc.message)
		}
		count := 0
		err = kernel.QueryCallback(tc.query, func(Fact) error { count++; return nil })
		if count != 0 || err == nil || !strings.Contains(err.Error(), tc.message) {
			t.Errorf("QueryCallback(%s) = %d rows, %v; want %q and no callbacks", tc.query, count, err, tc.message)
		}
	}
	if len(witness.calls) != 0 {
		t.Errorf("invalid or unbound reads reached the adapter: %v", witness.calls)
	}
}

func TestGraphQueryRejectsInvalidInputInCheckedRule(t *testing.T) {
	kernel := setupMockKernel(t)
	witness := &graphTextInputWitness{}
	virtual := NewVirtualStore(nil)
	virtual.SetGraphQuery(witness)
	kernel.SetVirtualStore(virtual)
	if err := kernel.Evaluate(); err != nil {
		t.Fatal(err)
	}
	const rule = `graph_invalid_input_hit() :- query_graph("links", 42, "empty-key record").`
	// The pinned checker accepts this ground premise without evaluating
	// observations. The live bridge must still validate the input type.
	if err := kernel.HotLoadRule(rule); err != nil {
		t.Fatalf("check fixture rule: %v", err)
	}
	if len(witness.calls) != 0 {
		t.Fatalf("checking the rule called the adapter: %v", witness.calls)
	}
	kernel.AppendPolicy("Decl graph_invalid_input_hit().\n" + rule)
	rows, err := kernel.Query("graph_invalid_input_hit")
	const message = "Params must be a string, name, or bytes"
	if len(rows) != 0 || err == nil || !strings.Contains(err.Error(), message) {
		t.Errorf("invalid rule observation = %v, %v; want input error and no facts", rows, err)
	}
	count := 0
	err = kernel.QueryCallback("graph_invalid_input_hit", func(Fact) error { count++; return nil })
	if count != 0 || err == nil || !strings.Contains(err.Error(), message) {
		t.Errorf("invalid rule callback = %d rows, %v; want input error and no callbacks", count, err)
	}
	if len(witness.calls) != 0 {
		t.Errorf("invalid rule reached the adapter: %v", witness.calls)
	}
}
