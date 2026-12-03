package core

import (
	"errors"
	"slices"
	"testing"

	"codeberg.org/TauCeti/mangle-go/ast"
)

func TestVirtualExternalPredicate_ShouldPushdown(t *testing.T) {
	v := &virtualExternalPredicate{}
	if v.ShouldPushdown() != false {
		t.Error("ShouldPushdown should always return false")
	}
}

func TestVirtualExternalPredicate_ShouldQuery(t *testing.T) {
	v := &virtualExternalPredicate{}
	if v.ShouldQuery(nil, nil, nil) != true {
		t.Error("ShouldQuery should always return true")
	}
}

func TestVirtualExternalPredicate_ExecuteQuery(t *testing.T) {
	ps := ast.PredicateSym{Symbol: "test_pred", Arity: 2}

	handlerCalled := false
	var passedQuery ast.Atom
	mockHandler := func(_ *VirtualStore, query ast.Atom) ([]ast.Atom, error) {
		handlerCalled = true
		passedQuery = query
		return []ast.Atom{
			{
				Predicate: ps,
				Args:      []ast.BaseTerm{ast.String("input_val"), ast.String("output_val")},
			},
		}, nil
	}

	v := &virtualExternalPredicate{
		predSym: ps,
		externalPredicateRegistration: externalPredicateRegistration{
			mode: "+-", handler: mockHandler,
		},
	}

	inputs := []ast.Constant{ast.String("input_val")}
	filters := []ast.BaseTerm{ast.Variable{Symbol: "OutVar"}}
	var cbCalled bool
	var cbOutputs []ast.BaseTerm
	cb := func(outputs []ast.BaseTerm) {
		cbCalled = true
		cbOutputs = outputs
	}

	err := v.ExecuteQuery(inputs, filters, nil, cb)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !handlerCalled {
		t.Error("expected handler to be called")
	}
	if passedQuery.Predicate.Symbol != "test_pred" || len(passedQuery.Args) != 2 {
		t.Errorf("unexpected query: %v", passedQuery)
	}
	if passedQuery.Args[0] != ast.String("input_val") {
		t.Errorf("expected arg[0] to be 'input_val', got: %v", passedQuery.Args[0])
	}
	if passedQuery.Args[1] != (ast.Variable{Symbol: "OutVar"}) {
		t.Errorf("expected arg[1] to be OutVar, got: %v", passedQuery.Args[1])
	}

	if !cbCalled {
		t.Error("expected callback to be called")
	}
	if len(cbOutputs) != 1 || cbOutputs[0] != ast.String("output_val") {
		t.Errorf("expected cbOutputs to contain 'output_val', got: %v", cbOutputs)
	}
}

func TestVirtualExternalPredicate_ExecuteQuery_Error(t *testing.T) {
	ps := ast.PredicateSym{Symbol: "test_pred", Arity: 1}
	mockHandler := func(_ *VirtualStore, query ast.Atom) ([]ast.Atom, error) {
		return nil, errors.New("some handler error")
	}
	v := &virtualExternalPredicate{
		predSym: ps,
		externalPredicateRegistration: externalPredicateRegistration{
			mode: "+", handler: mockHandler,
		},
	}
	err := v.ExecuteQuery([]ast.Constant{ast.String("val")}, nil, nil, func([]ast.BaseTerm) {})
	if err == nil || err.Error() != "some handler error" {
		t.Errorf("expected 'some handler error', got: %v", err)
	}
}

func TestVirtualStore_BuildExternalPredicates(t *testing.T) {
	var vs *VirtualStore
	if vs.BuildExternalPredicates() != nil {
		t.Error("expected nil map for nil virtual store")
	}

	vs = NewVirtualStoreWithConfig(nil, DefaultVirtualStoreConfig())
	callbacks := vs.BuildExternalPredicates()
	if callbacks == nil {
		t.Fatal("expected non-nil callbacks map")
	}

	expectedModes := map[string]string{
		"query_learned": "--", "query_session": "+--", "recall_similar": "+--",
		"query_knowledge_graph": "+--", "query_graph": "++-", "query_strategic": "---",
		"query_activations": "--", "has_learned": "-", "query_traces": "+----",
		"query_trace_stats": "+---",
	}
	if len(callbacks) != len(expectedModes) {
		t.Fatalf("registered %d callbacks, want %d", len(callbacks), len(expectedModes))
	}
	for name, mode := range expectedModes {
		pred := ast.PredicateSym{Symbol: name, Arity: len(mode)}
		callback, ok := callbacks[pred].(*virtualExternalPredicate)
		if !ok || callback.mode != mode || callback.store != vs {
			t.Errorf("registration of %s did not bind mode %q to this VirtualStore", pred, mode)
		}
	}
	learned := ast.PredicateSym{Symbol: "has_learned", Arity: 1}
	first := callbacks[learned]
	delete(callbacks, learned)
	independent := vs.BuildExternalPredicates()[learned]
	if independent == nil || independent == first {
		t.Fatal("rebuilding the public map did not create a fresh registration")
	}
}

func TestVirtualStoreBuildsOnlyCurrentExternalDeclarations(t *testing.T) {
	vs := NewVirtualStore(nil)
	learned := ast.PredicateSym{Symbol: "has_learned", Arity: 1}
	graph := ast.PredicateSym{Symbol: "query_graph", Arity: 3}
	wrongArity := ast.PredicateSym{Symbol: "query_graph", Arity: 2}
	unknown := ast.PredicateSym{Symbol: "unregistered", Arity: 1}
	external := &ast.Decl{Descr: []ast.Atom{ast.NewAtom(ast.DescrExternal)}}
	decls := map[ast.PredicateSym]*ast.Decl{
		learned: external, graph: {}, wrongArity: external, unknown: external,
	}
	callbacks := vs.buildExternalPredicates(decls)
	if len(callbacks) != 1 || callbacks[learned] == nil {
		t.Fatalf("first declarations produced %+v, want has_learned only", callbacks)
	}
	decls = map[ast.PredicateSym]*ast.Decl{graph: external}
	callbacks = vs.buildExternalPredicates(decls)
	if len(callbacks) != 1 || callbacks[graph] == nil {
		t.Fatalf("replacement declarations produced %+v, want query_graph only", callbacks)
	}
	if got := vs.buildExternalPredicates(map[ast.PredicateSym]*ast.Decl{}); len(got) != 0 {
		t.Fatalf("empty current program produced %+v", got)
	}
}

func TestExternalPredicateModesMatchLoadedCorpus(t *testing.T) {
	k := setupMockKernel(t)
	callbacks := NewVirtualStore(nil).BuildExternalPredicates()
	for pred, callback := range callbacks {
		decl := k.programInfo.Decls[pred]
		if decl == nil || !decl.IsExternal() {
			t.Errorf("no loaded external declaration for %s", pred)
			continue
		}
		mode := callback.(*virtualExternalPredicate).mode
		want := make(ast.Mode, len(mode))
		for i := range want {
			switch mode[i : i+1] {
			case ast.InputString:
				want[i] = ast.ArgModeInput
			case ast.OutputString:
				want[i] = ast.ArgModeOutput
			default:
				t.Fatalf("unsupported registered mode %q for %s", mode, pred)
			}
		}
		modes := decl.Modes()
		if !slices.ContainsFunc(modes, func(got ast.Mode) bool { return slices.Equal(got, want) }) {
			t.Errorf("registered mode %q for %s does not match loaded modes %v", mode, pred, modes)
		}
	}
}

func TestExternalBareEligibilityUsesBothModes(t *testing.T) {
	learned := ast.PredicateSym{Symbol: "has_learned", Arity: 1}
	external := ast.NewAtom(ast.DescrExternal)
	output := ast.NewAtom(ast.DescrMode, ast.String(ast.OutputString))
	input := ast.NewAtom(ast.DescrMode, ast.String(ast.InputString))
	inputOutput := ast.NewAtom(ast.DescrMode, ast.String(ast.InputOutputString))
	twoOutputs := ast.NewAtom(ast.DescrMode, ast.String(ast.OutputString), ast.String(ast.OutputString))
	threeOutputs := ast.NewAtom(ast.DescrMode, ast.String(ast.OutputString), ast.String(ast.OutputString), ast.String(ast.OutputString))
	for _, tc := range []struct {
		name string
		pred ast.PredicateSym
		desc []ast.Atom
		want bool
	}{
		{"all output", learned, []ast.Atom{external, output}, true},
		{"later all output alternative", learned, []ast.Atom{external, input, output}, true},
		{"non-external decl", learned, []ast.Atom{output}, false},
		{"missing explicit mode", learned, []ast.Atom{external}, false},
		{"input required by decl", learned, []ast.Atom{external, input}, false},
		{"input-or-output decl", learned, []ast.Atom{external, inputOutput}, false},
		{"wrong descriptor arity", learned, []ast.Atom{external, twoOutputs}, false},
		{"malformed mode argument", learned, []ast.Atom{external, ast.NewAtom(ast.DescrMode, ast.Number(1))}, false},
		{"unknown provider", ast.PredicateSym{Symbol: "unregistered", Arity: 1}, []ast.Atom{external, output}, false},
		{"wrong provider arity", ast.PredicateSym{Symbol: "has_learned", Arity: 2}, []ast.Atom{external, twoOutputs}, false},
		{"input required by provider", ast.PredicateSym{Symbol: "query_session", Arity: 3}, []ast.Atom{external, threeOutputs}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			decl := &ast.Decl{DeclaredAtom: ast.NewQuery(tc.pred), Descr: tc.desc}
			if got := canEnumerateExternalPredicate(tc.pred, decl); got != tc.want {
				t.Fatalf("bare eligibility = %t, want %t", got, tc.want)
			}
		})
	}
	decl := &ast.Decl{DeclaredAtom: ast.NewQuery(learned), Descr: []ast.Atom{external, output}}
	if allocs := testing.AllocsPerRun(100, func() {
		if !canEnumerateExternalPredicate(learned, decl) {
			t.Fatal("all-output registration became ineligible")
		}
	}); allocs != 0 {
		t.Fatalf("bare eligibility allocated %g objects per check, want 0", allocs)
	}
}
