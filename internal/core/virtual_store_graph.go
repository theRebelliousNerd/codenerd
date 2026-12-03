package core

import (
	"fmt"
	"strings"

	"codenerd/internal/logging"
	"codenerd/internal/types"

	"codeberg.org/TauCeti/mangle-go/ast"
)

// SetGraphQuery sets the graph query interface for world model access.
func (v *VirtualStore) SetGraphQuery(gq types.GraphQuery) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.graphQuery = gq
	logging.VirtualStoreDebug("GraphQuery interface attached for Mangle-World bridge")
}

// getQueryGraphAtoms handles query_graph(Type, Params, Result).
func (v *VirtualStore) getQueryGraphAtoms(query ast.Atom) ([]ast.Atom, error) {
	if len(query.Args) != 3 {
		return nil, nil
	}

	v.mu.RLock()
	gq := v.graphQuery
	v.mu.RUnlock()

	if gq == nil {
		return nil, nil
	}

	// 1. Extract QueryType
	qTypeTerm, ok := query.Args[0].(ast.Constant)
	if !ok {
		return nil, nil
	}
	qType := constStringValue(qTypeTerm)

	// Direct kernel reads bypass Mangle's mode check. Do not turn a free
	// variable (including one inside a structured term) into lookup data.
	paramTerm := query.Args[1]
	if _, constant := paramTerm.(ast.Constant); !constant {
		vars := make(map[ast.Variable]bool)
		ast.AddVars(paramTerm, vars)
		if len(vars) > 0 {
			return nil, fmt.Errorf("query_graph: Params must be bound")
		}
	}
	params := map[string]any{"arg": constStringValue(paramTerm)}

	// 3. Execute Query
	result, err := gq.QueryGraph(qType, params)
	if err != nil {
		// Missing evidence and unreadable evidence have different rule
		// semantics. Return the adapter's cause to both graph readers.
		return nil, fmt.Errorf("query_graph %q: %w", qType, err)
	}

	resTerm, err := goToMangleTerm(result)
	if err != nil {
		return nil, fmt.Errorf("query_graph %q: %w", qType, err)
	}

	// Return fact: query_graph(Type, Params, ResultVal)
	return []ast.Atom{ast.NewAtom("query_graph", query.Args[0], query.Args[1], resTerm)}, nil
}

// constStringValue extracts a constant term's value without round-tripping
// through surface syntax. String()/Bytes Symbol already holds the parsed
// value with escapes resolved; re-serializing and trimming quotes instead
// leaks backslashes ("A\"B" arrived as A\"B) and eats significant edge
// quotes. Names keep their leading-sigil strip.
func constStringValue(term ast.BaseTerm) string {
	if c, ok := term.(ast.Constant); ok {
		if c.Type == ast.StringType || c.Type == ast.BytesType {
			return c.Symbol
		}
		return strings.TrimPrefix(c.Symbol, "/")
	}
	return cleanMangleString(term.String())
}

// Helper to clean Mangle strings (remove quotes, leading slashes)
func cleanMangleString(s string) string {
	s = strings.TrimPrefix(s, "/")
	s = strings.Trim(s, "\"")
	return s
}

// goToMangleTerm converts graph results with an explicit Mangle representation.
func goToMangleTerm(val any) (ast.BaseTerm, error) {
	switch v := val.(type) {
	case string:
		return ast.String(v), nil
	case int:
		return ast.Number(int64(v)), nil
	case int64:
		return ast.Number(v), nil
	case float32:
		return ast.Float64(float64(v)), nil
	case float64:
		return ast.Float64(v), nil
	case bool:
		if v {
			return ast.TrueConstant, nil
		}
		return ast.FalseConstant, nil
	case []string:
		list := make([]ast.Constant, len(v))
		for i, s := range v {
			list[i] = ast.String(s)
		}
		return ast.List(list), nil
	default:
		return nil, fmt.Errorf("unsupported result type %T", val)
	}
}
