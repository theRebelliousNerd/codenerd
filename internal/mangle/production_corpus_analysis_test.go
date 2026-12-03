package mangle_test

import (
	"strings"
	"testing"

	"codenerd/internal/core"
	"codenerd/internal/mangle"

	"codeberg.org/TauCeti/mangle-go/analysis"
	"codeberg.org/TauCeti/mangle-go/ast"
)

func TestSchemasPlusPolicyAnalyzeTogether(t *testing.T) {
	schemas, policy, err := core.DefaultCorpusText()
	if err != nil {
		t.Fatal(err)
	}
	unit, err := mangle.ParseUnit(strings.NewReader(schemas + "\n" + policy))
	if err != nil {
		t.Fatal(err)
	}
	program, err := analysis.AnalyzeOneUnit(unit, nil)
	if err != nil {
		t.Fatal(err)
	}

	permitted := ast.PredicateSym{Symbol: "permitted", Arity: 3}
	pending := ast.PredicateSym{Symbol: "pending_action", Arity: 5}
	for _, predicate := range []ast.PredicateSym{
		{Symbol: "activation", Arity: 2},
		{Symbol: "active_strategy", Arity: 1},
		{Symbol: "next_action", Arity: 1},
		{Symbol: "clarification_needed", Arity: 1},
		{Symbol: "impacted", Arity: 1},
		{Symbol: "block_commit", Arity: 1},
		permitted,
	} {
		if _, ok := program.Decls[predicate]; !ok {
			t.Errorf("missing declaration for %v", predicate)
		}
		if _, ok := program.IdbPredicates[predicate]; !ok {
			t.Errorf("missing derived rule for %v", predicate)
		}
	}
	if _, ok := program.Decls[pending]; !ok {
		t.Fatalf("missing declaration for %v", pending)
	}
	for _, rule := range program.Rules {
		if rule.Head.Predicate == permitted && hasPositivePremises(rule, pending) {
			return
		}
	}
	t.Errorf("no %v rule consumes %v", permitted, pending)
}

// TestAllGLFilesCombinedAnalysis covers the complete standard shipped corpus.
// Runtime extensions and test data are outside the default source inventory.
func TestAllGLFilesCombinedAnalysis(t *testing.T) {
	t.Run("missing_schema_is_rejected", func(t *testing.T) {
		schemas, err := core.GetDefaultContent("schemas_intent.mg")
		if err != nil {
			t.Fatal(err)
		}
		policy, err := core.GetDefaultContent("policy/constitution.mg")
		if err != nil {
			t.Fatal(err)
		}
		engine, err := mangle.NewEngine(mangle.DefaultConfig(), nil)
		if err != nil {
			t.Fatal(err)
		}
		err = engine.LoadSchemaSources(
			mangle.SchemaSource{Name: "schemas_intent.mg", Content: schemas},
			mangle.SchemaSource{Name: "policy/constitution.mg", Content: policy},
		)
		if err == nil || !strings.Contains(err.Error(), "could not find predicate pending_action(") {
			t.Fatalf("expected native analysis to reject the missing pending_action/5 declaration, got %v", err)
		}
		if engine.GetProgramInfo() != nil {
			t.Fatal("incomplete source published an analyzed program")
		}
	})

	t.Run("shipped_corpus_is_stratified", func(t *testing.T) {
		schemas, policy, err := core.DefaultCorpusText()
		if err != nil {
			t.Fatal(err)
		}
		engine, err := mangle.NewEngine(mangle.DefaultConfig(), nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := engine.LoadSchemaSources(
			mangle.SchemaSource{Name: "default schemas", Content: schemas},
			mangle.SchemaSource{Name: "default policy", Content: policy},
		); err != nil {
			t.Fatal(err)
		}
		program := engine.GetProgramInfo()
		if program == nil {
			t.Fatal("standalone engine did not publish the analyzed corpus")
		}

		impacted := ast.PredicateSym{Symbol: "impacted", Arity: 1}
		fileUnit := ast.PredicateSym{Symbol: "file_unit", Arity: 2}
		importUnit := ast.PredicateSym{Symbol: "import_unit", Arity: 2}
		userIntent := ast.PredicateSym{Symbol: "user_intent", Arity: 5}
		currentCampaign := ast.PredicateSym{Symbol: "current_campaign", Arity: 1}
		progress, err := ast.Name("/show_campaign_progress")
		if err != nil {
			t.Fatal(err)
		}
		progressHead := ast.Atom{
			Predicate: ast.PredicateSym{Symbol: "next_action", Arity: 1},
			Args:      []ast.BaseTerm{progress},
		}
		var recursiveImpact, campaignProgress bool
		for _, rule := range program.Rules {
			if rule.Head.Predicate == impacted && hasPositivePremises(rule, impacted, fileUnit, importUnit) {
				recursiveImpact = true
			}
			if rule.Head.Equals(progressHead) && hasPositivePremises(rule, userIntent, currentCampaign) {
				campaignProgress = true
			}
		}
		if !recursiveImpact {
			t.Error("policy/impact.mg recursive impact rule is missing its dependency premises")
		}
		if !campaignProgress {
			t.Error("campaign_rules.mg progress action is missing its intent and campaign premises")
		}
	})
}

func hasPositivePremises(rule ast.Clause, predicates ...ast.PredicateSym) bool {
	for _, predicate := range predicates {
		found := false
		for _, premise := range rule.Premises {
			if atom, ok := premise.(ast.Atom); ok && atom.Predicate == predicate {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}
