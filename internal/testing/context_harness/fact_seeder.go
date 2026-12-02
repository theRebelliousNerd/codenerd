package context_harness

import (
	"fmt"
	"strings"

	"codenerd/internal/core"
	"codenerd/internal/mangle"
	"codenerd/internal/types"

	"codeberg.org/TauCeti/mangle-go/ast"
)

// parseInitialFacts parses the scenario's Mangle facts before starting turns.
func parseInitialFacts(scenario *Scenario) ([]core.Fact, error) {
	facts := make([]core.Fact, 0, len(scenario.InitialFacts))
	for _, text := range scenario.InitialFacts {
		fact, err := parseMangleFact(text)
		if err != nil {
			return nil, fmt.Errorf("initial fact %q: %w", text, err)
		}
		facts = append(facts, fact)
	}
	return facts, nil
}

func parseMangleFact(text string) (core.Fact, error) {
	text = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(text), "."))
	if text == "" {
		return core.Fact{}, fmt.Errorf("empty fact")
	}
	atom, err := mangle.ParseAtom(text)
	if err != nil {
		return core.Fact{}, err
	}
	fact := core.Fact{Predicate: atom.Predicate.Symbol, Args: make([]any, 0, len(atom.Args))}
	for _, term := range atom.Args {
		value, ok := term.(ast.Constant)
		if !ok {
			return core.Fact{}, fmt.Errorf("scenario seeds require ground literals, got %s", term)
		}
		switch value.Type {
		case ast.NameType:
			fact.Args = append(fact.Args, types.MangleAtom(value.Symbol))
		case ast.StringType:
			if strings.HasPrefix(value.Symbol, "/") {
				fact.Args = append(fact.Args, types.MangleString(value.Symbol))
			} else {
				fact.Args = append(fact.Args, value.Symbol)
			}
		case ast.NumberType:
			fact.Args = append(fact.Args, value.NumValue)
		case ast.Float64Type:
			f, err := value.Float64Value()
			if err != nil {
				return core.Fact{}, err
			}
			fact.Args = append(fact.Args, f)
		default:
			return core.Fact{}, fmt.Errorf("unsupported seed literal %s", value)
		}
	}
	return fact, nil
}

// loadSeedFacts requires exact declared signatures because the kernel can
// retain undeclared EDB rows for diagnostics. AssertBatch reports rejected
// bound types, so those cannot silently survive only in the retrieval pool.
func loadSeedFacts(kernel *core.RealKernel, facts []core.Fact) error {
	if len(facts) == 0 {
		return nil
	}
	signatures := make(map[string]bool)
	for _, signature := range kernel.GetDeclaredPredicates() {
		signatures[signature] = true
	}
	for _, fact := range facts {
		signature := fmt.Sprintf("%s/%d", fact.Predicate, len(fact.Args))
		if !signatures[signature] {
			return fmt.Errorf("seed %s has undeclared signature %s", fact, signature)
		}
	}
	return kernel.AssertBatch(facts)
}
