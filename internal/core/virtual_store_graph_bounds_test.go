package core

import (
	"strings"
	"testing"

	"codenerd/internal/store"
)

func TestCandidateBounds_CheckedGraphWitnesses(t *testing.T) {
	db, err := store.NewLocalStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.StoreLink("fixture", "related_to", "neighbor", 1, nil); err != nil {
		t.Fatal(err)
	}
	kernel := setupMockKernel(t)
	virtual := NewVirtualStore(nil)
	virtual.SetGraphQuery(store.NewLocalStoreGraphAdapter(db))
	kernel.SetVirtualStore(virtual)
	if err := kernel.Evaluate(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, body string }{
		{"graph_list_literal", `query_graph("links", "fixture", ["neighbor"])`},
		{"graph_path_true", `query_graph("path", "fixture->neighbor", /true)`},
		{"graph_path_false", `query_graph(/path, "neighbor->fixture", /false)`},
		{"graph_name_inputs", `query_graph(/links, /fixture, ["neighbor"])`},
		{"graph_bytes_inputs", `query_graph(b"links", b"fixture", ["neighbor"])`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rule := tc.name + "() :- " + tc.body + "."
			if err := kernel.HotLoadRule(rule); err != nil {
				t.Errorf("candidate rule for a real graph witness rejected: %v", err)
			}
			kernel.AppendPolicy("Decl " + tc.name + "().\n" + rule)
			if rows, err := kernel.Query(tc.name); len(rows) != 1 || err != nil {
				t.Fatalf("actual evaluation of %s = %v, %v; want one witness", rule, rows, err)
			}
		})
	}
	for _, tc := range []struct{ rule, query, want string }{
		{`Decl graph_local_result(Value) bound [fn:Union(fn:List(/string), fn:Singleton(/true), fn:Singleton(/false))].
          graph_local_result(R) :- query_graph("links", "fixture", R).`, `graph_local_result(R)`, `["neighbor"]`},
		{`Decl graph_result(Value) bound [fn:Union(fn:List(/string), fn:Singleton(/true), fn:Singleton(/false), /string, /number, /float64)].
          graph_result(R) :- query_graph("links", "fixture", R).`, `graph_result(R)`, `["neighbor"]`},
		{`Decl graph_member(Value) bound [/string].
          graph_member(V) :- query_graph(/links, /fixture, R), :list:member(V, R).`, `graph_member("neighbor")`, "neighbor"},
		{`Decl graph_bool(Value) bound [/name].
          graph_bool(R) :- query_graph("path", "fixture->neighbor", R), R = /true .`, `graph_bool(/true)`, "/true"},
	} {
		if err := kernel.HotLoadRule(tc.rule); err != nil {
			t.Errorf("typed candidate rule for a real graph witness rejected: %v", err)
		}
		kernel.AppendPolicy(tc.rule)
		if rows := diffAssertSameSet(t, kernel, tc.query); len(rows) != 1 || rows[0].Args[0] != tc.want {
			t.Errorf("checked consumer %s = %v; want one witness %q", tc.query, rows, tc.want)
		}
	}
	if rows := diffAssertSameSet(t, kernel, `graph_local_result(["neighbor"])`); len(rows) != 1 {
		t.Errorf("ground lookup of checked graph result returned %v, want one row", rows)
	}
	if rows := diffAssertSameSet(t, kernel, `graph_local_result(["absent"])`); len(rows) != 0 {
		t.Errorf("ground lookup returned unrelated graph result %v", rows)
	}
	for _, bound := range []string{"/number", "/string", "/time"} {
		bad := "Decl graph_unsupported_result(Value) bound [" + bound + "].\n" +
			`graph_unsupported_result(R) :- query_graph("links", "fixture", R).`
		if err := kernel.HotLoadRule(bad); err == nil || !strings.Contains(err.Error(), "type bounds") {
			t.Errorf("mistyped %s passed, err=%v", bad, err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := kernel.Query(`query_graph("links", "fixture", R)`); err == nil {
		t.Fatal("live graph read unexpectedly succeeded after closing the store")
	}
	const noRead = `Decl graph_check_without_read(Value) bound [fn:Union(fn:List(/string), fn:Singleton(/true), fn:Singleton(/false))].
		graph_check_without_read(R) :- query_graph("links", "fixture", R).`
	if err := kernel.HotLoadRule(noRead); err != nil {
		t.Errorf("checked LocalStore candidate attempted a read or lost its known result types: %v", err)
	}
}

func TestCandidateBounds_CheckedObservationAliases(t *testing.T) {
	db, err := store.NewLocalStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.StoreFact("fixture", []any{"marker"}, "fact", 1); err != nil {
		t.Fatal(err)
	}
	if err := db.StoreKnowledgeAtom("strategic/vision", "/release", 0.9, "fixture"); err != nil {
		t.Fatal(err)
	}
	if err := db.GetTraceStore().StoreReasoningTrace(&store.ReasoningTrace{
		ID: "/trace-fixture", ShardID: "fixture-shard", ShardType: "coder",
		SessionID: "fixture", Success: true, DurationMs: 42,
	}); err != nil {
		t.Fatal(err)
	}
	kernel := setupMockKernel(t)
	virtual := NewVirtualStore(nil)
	virtual.SetLocalDB(db)
	kernel.SetVirtualStore(virtual)
	if err := kernel.Evaluate(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, body string }{
		{"learned_alias_hit", `has_learned(/fixture)`},
		{"learned_row_alias_hit", `query_learned(/fixture, _)`},
		{"strategic_text_hit", `query_strategic(/vision, "/release", 90)`},
		{"trace_id_hit", `query_traces(/coder, 50, "/trace-fixture", /true, 42)`},
		{"trace_alias_hit", `query_traces("coder", 50, _, /true, 42)`},
		{"trace_stats_alias_hit", `query_trace_stats("/coder", 1, 0, 42)`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rule := tc.name + "() :- " + tc.body + "."
			if err := kernel.HotLoadRule(rule); err != nil {
				t.Errorf("candidate rule for a real observation rejected: %v", err)
			}
			kernel.AppendPolicy("Decl " + tc.name + "().\n" + rule)
			if rows, err := kernel.Query(tc.name); len(rows) != 1 || err != nil {
				t.Fatalf("actual evaluation of %s = %v, %v; want one witness", rule, rows, err)
			}
			if rows := diffAssertSameSet(t, kernel, tc.body); len(rows) != 1 {
				t.Errorf("live read of %s = %v; want one witness", tc.body, rows)
			}
		})
	}
}

func TestCandidateBounds_CheckedCustomGraphForwarding(t *testing.T) {
	for _, tc := range []struct {
		name, bound, literal string
		result               any
	}{
		{"text", "/string", `"observed"`, "observed"},
		{"integer", "/number", "42", 42},
		{"decimal", "/float64", "1.5", 1.5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			kernel := setupMockKernel(t)
			virtual := NewVirtualStore(nil)
			witness := &graphArgumentWitness{backend: &mockGraphQuery{result: tc.result}}
			virtual.SetGraphQuery(witness)
			kernel.SetVirtualStore(virtual)
			if err := kernel.Evaluate(); err != nil {
				t.Fatal(err)
			}
			const domain = "fn:Union(fn:List(/string), fn:Singleton(/true), fn:Singleton(/false), /string, /number, /float64)"
			rules := `Decl custom_graph_union(Result) bound [` + domain + `].
				custom_graph_union(R) :- query_graph("custom", "fixture", R).`
			rules += "\nDecl custom_graph_result(Result) bound [" + tc.bound + "].\n" +
				`custom_graph_result(R) :- query_graph("custom", "fixture", R), R = ` + tc.literal + "."
			if err := kernel.HotLoadRule(rules); err != nil {
				t.Errorf("custom adapter candidates rejected: %v", err)
			}
			if len(witness.inputs) != 0 {
				t.Errorf("candidate validation read the adapter: %v", witness.inputs)
			}
			kernel.AppendPolicy(rules)
			for _, pred := range []string{"custom_graph_union", "custom_graph_result"} {
				if rows := diffAssertSameSet(t, kernel, pred+"("+tc.literal+")"); len(rows) != 1 {
					t.Errorf("%s = %v; want the adapter's typed value", pred, rows)
				}
			}
		})
	}
}

func TestCandidateBounds_RejectsUnprovenCustomGraphString(t *testing.T) {
	kernel := setupMockKernel(t)
	virtual := NewVirtualStore(nil)
	witness := &graphArgumentWitness{backend: &mockGraphQuery{result: 42}}
	virtual.SetGraphQuery(witness)
	kernel.SetVirtualStore(virtual)
	if err := kernel.Evaluate(); err != nil {
		t.Fatal(err)
	}
	const rule = `Decl text_only(X) bound [/string].
		text_only(X) :- query_graph("custom", "fixture", X).`
	err := kernel.HotLoadRule(rule)
	if len(witness.inputs) != 0 {
		t.Errorf("candidate validation read the adapter: %v", witness.inputs)
	}
	if err == nil {
		kernel.AppendPolicy(rule)
		rows, queryErr := kernel.Query("text_only")
		t.Fatalf("accepted an unguarded string-only rule, then materialized %v, %v", rows, queryErr)
	}
	if !strings.Contains(err.Error(), "type bounds") {
		t.Errorf("want rejection for unproven output type, got %v", err)
	}
}
