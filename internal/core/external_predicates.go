package core

import (
	"strings"

	"codenerd/internal/logging"

	"codeberg.org/TauCeti/mangle-go/ast"
	"codeberg.org/TauCeti/mangle-go/engine"
)

// Each provider shares its registration across query dispatch and Mangle
// evaluation. The immutable mode uses Mangle's '+' and '-' notation, and its
// length is the registered arity. Method expressions leave the store unbound.
type externalPredicateRegistration struct {
	mode    string
	handler func(*VirtualStore, ast.Atom) ([]ast.Atom, error)
}

var externalPredicateRegistrations = map[string]externalPredicateRegistration{
	"query_learned":         {"--", (*VirtualStore).getQueryLearnedAtoms},
	"query_session":         {"+--", (*VirtualStore).getQuerySessionAtoms},
	"recall_similar":        {"+--", (*VirtualStore).getRecallSimilarAtoms},
	"query_knowledge_graph": {"+--", (*VirtualStore).getQueryKnowledgeGraphAtoms},
	"query_graph":           {"++-", (*VirtualStore).getQueryGraphAtoms},
	"query_strategic":       {"---", (*VirtualStore).getQueryStrategicAtoms},
	"query_activations":     {"--", (*VirtualStore).getQueryActivationsAtoms},
	"has_learned":           {"-", (*VirtualStore).getHasLearnedAtoms},
	"query_traces":          {"+----", (*VirtualStore).getQueryTracesAtoms},
	"query_trace_stats":     {"+---", (*VirtualStore).getQueryTraceStatsAtoms},
}

// virtualExternalPredicate binds one registration to the current VirtualStore
// for the Mangle engine's ExternalPredicateCallback interface.
type virtualExternalPredicate struct {
	predSym ast.PredicateSym
	store   *VirtualStore
	externalPredicateRegistration
}

// ShouldPushdown returns false because these providers handle one predicate
// per call and do not accept pushed-down subgoals.
func (v *virtualExternalPredicate) ShouldPushdown() bool { return false }

// ShouldQuery leaves supported queries to the handler, which may read an
// attached data store and return a provider error.
func (v *virtualExternalPredicate) ShouldQuery(inputs []ast.Constant, filters []ast.BaseTerm, pushdown []ast.Term) bool {
	return true
}

// ExecuteQuery reconstructs the full query atom from inputs and filters,
// delegates to the legacy handler, and emits output tuples via the callback.
func (v *virtualExternalPredicate) ExecuteQuery(inputs []ast.Constant, filters []ast.BaseTerm, pushdown []ast.Term, cb func([]ast.BaseTerm)) error {
	// Reconstruct the full query atom for the legacy handler.
	// Input positions get constants from `inputs`, output positions get
	// their original terms (variable or constant) from `filters`.
	args := make([]ast.BaseTerm, len(v.mode))
	inputIdx, filterIdx := 0, 0
	for i := range len(v.mode) {
		if v.mode[i:i+1] == ast.InputString {
			args[i] = inputs[inputIdx]
			inputIdx++
		} else {
			args[i] = filters[filterIdx]
			filterIdx++
		}
	}
	query := ast.Atom{Predicate: v.predSym, Args: args}

	// Call the legacy handler.
	results, err := v.handler(v.store, query)
	if err != nil {
		logging.Get(logging.CategoryVirtualStore).Error(
			"External predicate %s query failed: %v", v.predSym.Symbol, err)
		return err
	}

	// Extract output positions from each result atom and emit via callback.
	// When all arguments are inputs, cb(nil) signals a matching fact.
	for _, atom := range results {
		var outputs []ast.BaseTerm
		for i := range len(v.mode) {
			if v.mode[i:i+1] != ast.InputString && i < len(atom.Args) {
				outputs = append(outputs, atom.Args[i])
			}
		}
		cb(outputs)
	}
	return nil
}

// BuildExternalPredicates returns a caller-owned callback map of the
// VirtualStore's native Mangle providers.
func (v *VirtualStore) BuildExternalPredicates() map[ast.PredicateSym]engine.ExternalPredicateCallback {
	if v == nil {
		return nil
	}
	callbacks := v.buildExternalPredicates(nil)
	logging.VirtualStoreDebug("Built %d external predicate callbacks", len(callbacks))
	return callbacks
}

// buildExternalPredicates binds registrations to this store. When decls is
// supplied, only matching external declarations in the current program count.
func (v *VirtualStore) buildExternalPredicates(decls map[ast.PredicateSym]*ast.Decl) map[ast.PredicateSym]engine.ExternalPredicateCallback {
	var callbacks map[ast.PredicateSym]engine.ExternalPredicateCallback
	for name, registration := range externalPredicateRegistrations {
		pred := ast.PredicateSym{Symbol: name, Arity: len(registration.mode)}
		if decls != nil {
			if decl := decls[pred]; decl == nil || !decl.IsExternal() {
				continue
			}
		}
		if callbacks == nil {
			capacity := len(externalPredicateRegistrations)
			if decls != nil {
				capacity = min(capacity, len(decls))
			}
			callbacks = make(map[ast.PredicateSym]engine.ExternalPredicateCallback, capacity)
		}
		callbacks[pred] = &virtualExternalPredicate{
			predSym: pred, store: v, externalPredicateRegistration: registration,
		}
	}
	return callbacks
}

// canEnumerateExternalPredicate checks both the provider and current
// declaration without building callbacks or materializing Decl.Modes().
func canEnumerateExternalPredicate(pred ast.PredicateSym, decl *ast.Decl) bool {
	registration, registered := externalPredicateRegistrations[pred.Symbol]
	if !registered || len(registration.mode) != pred.Arity || strings.Trim(registration.mode, ast.OutputString) != "" || decl == nil || !decl.IsExternal() {
		return false
	}
	for _, desc := range decl.Descr {
		if desc.Predicate.Symbol == ast.DescrMode && isAllOutputDescriptor(desc.Args, pred.Arity) {
			return true
		}
	}
	return false
}

// As in ast.Decl.Modes, only string constants in a nonempty mode are valid.
func isAllOutputDescriptor(args []ast.BaseTerm, arity int) bool {
	if len(args) == 0 || len(args) != arity {
		return false
	}
	for _, arg := range args {
		mode, ok := arg.(ast.Constant)
		if !ok || mode.Type != ast.StringType || mode.Symbol != ast.OutputString {
			return false
		}
	}
	return true
}
