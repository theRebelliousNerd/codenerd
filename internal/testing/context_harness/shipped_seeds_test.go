package context_harness

import (
	"context"
	"fmt"
	"io"
	"slices"
	"testing"

	activation "codenerd/internal/context"
	"codenerd/internal/core"
)

func TestRegisteredIntegrationSeedsReachScenarioKernel(t *testing.T) {
	kernel, err := core.NewRealKernel()
	if err != nil {
		t.Fatal(err)
	}
	engine := NewRealIntegrationEngine(kernel, nil, nil, activation.DefaultConfig())
	h := NewHarnessWithObservability(kernel, SimulatorConfig{Mode: RealMode, MaxTurns: 1}, io.Discard, "console",
		nil, nil, nil, nil, nil, nil, engine)
	for _, scenario := range ScenariosByCategory(CategoryIntegration) {
		if len(scenario.InitialFacts) == 0 {
			continue
		}
		t.Run(scenario.ScenarioID, func(t *testing.T) {
			if _, err := h.RunScenario(context.Background(), scenario.ScenarioID); err != nil {
				t.Fatal(err)
			}
			facts, err := parseInitialFacts(scenario)
			if err != nil {
				t.Fatal(err)
			}
			declared := kernel.GetDeclaredPredicates()
			rowsByPredicate := make(map[string][]core.Fact)
			for _, fact := range facts {
				sig := fmt.Sprintf("%s/%d", fact.Predicate, len(fact.Args))
				inSchema := slices.Contains(declared, sig)
				inEDB := hasScenarioFact(engine.kernel, fact)
				if !inSchema || !inEDB {
					t.Errorf("seed %s: declared=%t stored=%t", fact, inSchema, inEDB)
					continue
				}
				rows, queried := rowsByPredicate[fact.Predicate]
				if !queried {
					rows, err = engine.kernel.Query(fact.Predicate)
					if err != nil {
						t.Fatal(err)
					}
					rowsByPredicate[fact.Predicate] = rows
				}
				if !slices.ContainsFunc(rows, func(row core.Fact) bool { return row.String() == fact.String() }) {
					t.Errorf("seed %s not visible to the kernel query", fact)
				}
				if hasScenarioFact(kernel, fact) {
					t.Errorf("seed %s leaked into the baseline kernel", fact)
				}
			}
		})
	}
}

func TestRealScenarioSeedRejectsUndeclaredArityAndWrongType(t *testing.T) {
	kernel, err := core.NewRealKernel()
	if err != nil {
		t.Fatal(err)
	}
	engine := NewRealIntegrationEngine(kernel, nil, nil, activation.DefaultConfig())
	for _, text := range []string{
		`campaign_phase("auth-migration", "implementation", 2)`,
		`learned_preference("prefer_explicit_returns", 3)`,
	} {
		fact, err := parseMangleFact(text)
		if err != nil {
			t.Fatal(err)
		}
		if err := engine.SeedFacts([]core.Fact{fact}); err == nil {
			t.Fatalf("seed %s should be rejected", fact)
		}
		if hasScenarioFact(engine.kernel, fact) || len(engine.allFacts) != 0 {
			t.Fatalf("rejected seed %s leaked into the scenario", fact)
		}
	}
}
