package mangle

import (
	"reflect"
	"testing"
)

func TestEngineCompositeConstantsSurviveResultProjection(t *testing.T) {
	e, err := NewEngine(DefaultConfig(), nil)
	if err != nil {
		t.Fatal(err)
	}
	const program = `
Decl sample(L, M, P, S, E, EL, EM, ES) bound [/any, /any, /any, /any, /string, /any, /any, /any].
sample(L, M, P, S, E, EL, EM, ES) :-
  L = ["/tag", /tag, [""]],
  M = [/key : [1, ""]],
  P = fn:pair(/left, ["/right"]),
  S = {/label : fn:pair(2, "")},
  E = "",
  EL = [],
  EM = fn:map(),
  ES = {}.
`
	if err := e.LoadSchemaString(program); err != nil {
		t.Fatal(err)
	}
	if err := e.Evaluate(); err != nil {
		t.Fatal(err)
	}
	want := []any{
		`["/tag", /tag, [""]]`,
		`[/key : [1, ""]]`,
		`fn:pair(/left, ["/right"])`,
		`{/label : fn:pair(2, "")}`,
		"",
		"[]",
		"fn:map()",
		"{}",
	}
	columns := []string{"L", "M", "P", "S", "E", "EL", "EM", "ES"}
	result, err := e.Query(t.Context(), "sample(L, M, P, S, E, EL, EM, ES)")
	if err != nil || len(result.Bindings) != 1 {
		t.Fatalf("query returned %+v, %v", result, err)
	}
	got := make([]any, len(columns))
	for i, column := range columns {
		got[i] = result.Bindings[0][column]
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("query values = %#v, want %#v", got, want)
	}

	checkFacts := func(source string, rows []Fact) {
		t.Helper()
		if len(rows) != 1 || !reflect.DeepEqual(rows[0].Args, want) {
			t.Errorf("%s rows = %#v, want one row with %#v", source, rows, want)
		}
	}
	facts, err := e.GetFacts("sample")
	if err != nil {
		t.Fatal(err)
	}
	checkFacts("GetFacts", facts)
	checkFacts("QueryFacts", e.QueryFacts("sample"))
	var iterated []Fact
	for fact := range e.GetFactsSeq("sample") {
		iterated = append(iterated, fact)
	}
	checkFacts("GetFactsSeq", iterated)
}
