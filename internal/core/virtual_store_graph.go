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

	// A query with no operation to dispatch still yields no rows.
	if _, unbound := query.Args[0].(ast.Variable); unbound {
		return nil, nil
	}
	qType, ok := graphInputText(query.Args[0])
	if !ok {
		return nil, fmt.Errorf("query_graph: QueryType must be a string, name, or bytes")
	}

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
	text, ok := graphInputText(paramTerm)
	if !ok {
		return nil, fmt.Errorf("query_graph: Params must be a string, name, or bytes")
	}
	params := map[string]any{"arg": text}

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

// graphInputText reads only the declared text types. String and byte symbols
// already contain the parsed value, including any significant edge quotes.
// Name literals retain the adapter's convention of ignoring the name sigil.
func graphInputText(term ast.BaseTerm) (string, bool) {
	c, ok := term.(ast.Constant)
	if !ok {
		return "", false
	}
	switch c.Type {
	case ast.StringType, ast.BytesType:
		return c.Symbol, true
	case ast.NameType:
		return strings.TrimPrefix(c.Symbol, "/"), true
	default:
		return "", false
	}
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
