package core

import (
	"errors"
	"maps"
	"slices"
	"testing"
)

func TestQueryMatchesGroundStructuredLiterals(t *testing.T) {
	const program = `
Decl stored_value(Value, Label) bound [/any, /string].
Decl derived_value(Value, Label) bound [/any, /string].
Decl paired_values(A, B, Label) bound [/any, /any, /string].

stored_value([], "empty").
stored_value(["neighbor"], "list").
stored_value(["neighbor", "tail"], "longer").
stored_value(["tail", "neighbor"], "reordered").
stored_value("neighbor", "string").
stored_value(1, "number").
stored_value([1], "numeric list").
stored_value([["neighbor", 1], ["/label"]], "nested").
stored_value([["neighbor", 1.0], ["/label"]], "float").
stored_value([["neighbor", 1], [/label]], "name").
stored_value([/kind: ["neighbor"], /count: 1], "map").
stored_value({/kind: ["neighbor"], /count: 1}, "struct").
stored_value(fn:pair("neighbor", 1), "pair").
stored_value(["neighbor", 1], "pair elements in list").

paired_values([/label], [/label], "diagonal").
paired_values([/label], ["/label"], "typed mismatch").

derived_value(V, L) :- stored_value(V, L).
`
	k := newTracedKernel(t, program, nil)
	check := func(t *testing.T, query string, want ...string) {
		t.Helper()
		labels := func(facts []Fact) []string {
			t.Helper()
			var labels []string
			for _, f := range facts {
				label, ok := f.Args[len(f.Args)-1].(string)
				if !ok {
					t.Fatalf("fact label is not a string: %+v", f)
				}
				labels = append(labels, label)
			}
			slices.Sort(labels)
			return labels
		}
		rows, err := k.Query(query)
		if err != nil || !slices.Equal(labels(rows), want) {
			t.Errorf("Query(%s) = %v, %v; want labels %v", query, rows, err, want)
		}
		var streamed []Fact
		err = k.QueryCallback(query, func(f Fact) error {
			streamed = append(streamed, f)
			return nil
		})
		if err != nil || !slices.Equal(labels(streamed), want) {
			t.Errorf("QueryCallback(%s) = %v, %v; want labels %v", query, streamed, err, want)
		}
	}

	// Establish actual stored and derived list values via the wildcard query.
	for _, pred := range []string{"stored_value", "derived_value"} {
		rows, err := k.Query(pred + `(R, "list")`)
		if err != nil || len(rows) != 1 || rows[0].Args[0] != `["neighbor"]` {
			t.Fatalf("%s variable query did not read the real list: %v, %v", pred, rows, err)
		}
	}

	for _, tc := range []struct {
		name, term string
		want       []string
	}{
		{"exact list", `["neighbor"]`, []string{"list"}},
		{"empty list", `[]`, []string{"empty"}},
		{"first list ordering", `["neighbor", "tail"]`, []string{"longer"}},
		{"reverse list ordering", `["tail", "neighbor"]`, []string{"reordered"}},
		{"sibling string", `"neighbor"`, []string{"string"}},
		{"nested number and string", `[["neighbor", 1], ["/label"]]`, []string{"nested"}},
		{"nested float", `[["neighbor", 1.0], ["/label"]]`, []string{"float"}},
		{"nested name", `[["neighbor", 1], [/label]]`, []string{"name"}},
		{"map order independent", `[/count: 1, /kind: ["neighbor"]]`, []string{"map"}},
		{"struct distinct from map", `{/count: 1, /kind: ["neighbor"]}`, []string{"struct"}},
		{"pair distinct from list", `fn:pair("neighbor", 1)`, []string{"pair"}},
		{"list distinct from pair", `["neighbor", 1]`, []string{"pair elements in list"}},
		{"map typed key mismatch", `[/count: 1, "/kind": ["neighbor"]]`, nil},
		{"map value mismatch", `[/count: 2, /kind: ["neighbor"]]`, nil},
		{"list length mismatch", `["tail", "neighbor", "tail"]`, nil},
		{"unbound nested variable", `[X]`, nil},
		{"nonconstructor expression", `fn:len(["neighbor"])`, nil},
		{"nested nonconstructor expression", `[fn:len(["neighbor"])]`, nil},
		{"invalid pair arity", `fn:pair("neighbor")`, nil},
	} {
		for _, pred := range []string{"stored_value", "derived_value"} {
			t.Run(pred+"/"+tc.name, func(t *testing.T) {
				check(t, pred+"("+tc.term+", L)", tc.want...)
			})
		}
	}

	check(t, `paired_values(X, X, L)`, "diagonal")
	check(t, `paired_values(_, _, L)`, "diagonal", "typed mismatch")
	check(t, `?paired_values([/label], ["/label"], L)`, "typed mismatch")
	trace, err := k.TraceQuery(t.Context(), `derived_value(["neighbor"], L)`)
	if err != nil || len(trace.RootNodes) != 1 || trace.RootNodes[0].Fact.Args[1] != "list" {
		t.Errorf("TraceQuery exact list = %+v, %v", trace, err)
	}

	stop := errors.New("stop after structured match")
	calls := 0
	err = k.QueryCallback(`derived_value(["neighbor"], L)`, func(Fact) error {
		calls++
		return stop
	})
	if !errors.Is(err, stop) || calls != 1 {
		t.Errorf("structured callback stopped after %d calls with %v, want one call and the callback error", calls, err)
	}
}

func TestQueryReturnsStructValues(t *testing.T) {
	const program = `
Decl stored_record(Label, Value) bound [/string, /any].
Decl copied_record(Label, Value) bound [/string, /any].
stored_record("record", {/field: ["text", /name]}).
stored_record("empty record", {}).
stored_record("empty string", "").
copied_record(L, V) :- stored_record(L, V).
`
	k := newTracedKernel(t, program, nil)
	want := map[string]string{
		"record":       `{/field : ["text", /name]}`,
		"empty record": "{}",
		"empty string": "",
	}
	check := func(view string, rows []Fact) {
		t.Helper()
		got := make(map[string]string, len(rows))
		for _, row := range rows {
			if len(row.Args) != 2 {
				t.Fatalf("%s returned unexpected fact %#v", view, row)
			}
			label, okLabel := row.Args[0].(string)
			value, okValue := row.Args[1].(string)
			if !okLabel || !okValue {
				t.Fatalf("%s returned unexpected argument types %#v", view, row.Args)
			}
			got[label] = value
		}
		if len(rows) != len(want) || !maps.Equal(got, want) {
			t.Errorf("%s returned %q, want %q", view, got, want)
		}
	}
	all, err := k.QueryAll()
	if err != nil {
		t.Fatal(err)
	}
	for _, predicate := range []string{"stored_record", "copied_record"} {
		rows, err := k.Query(predicate)
		if err != nil {
			t.Fatal(err)
		}
		check("Query "+predicate, rows)
		var streamed []Fact
		err = k.QueryCallback(predicate+"(L, V)", func(f Fact) error {
			streamed = append(streamed, f)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		check("QueryCallback "+predicate, streamed)
		check("QueryAll "+predicate, all[predicate])
	}
}
