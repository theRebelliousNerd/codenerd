package core

import (
	"context"
	"fmt"
	"math"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
	"weak"

	"codenerd/internal/logging"
	"codenerd/internal/mangle"
	"codenerd/internal/types"

	"codeberg.org/TauCeti/mangle-go/analysis"
	"codeberg.org/TauCeti/mangle-go/ast"
	"codeberg.org/TauCeti/mangle-go/functional"
	"codeberg.org/TauCeti/mangle-go/symbols"
)

// bareDeclIndexCache groups an analyzed program's Decls by predicate symbol
// so bare-predicate queries avoid scanning every Decl on each call.
// analysis.ProgramInfo is immutable after analysis and shared across kernels
// via the compiled-program cache, so an entry stays valid for the program's
// lifetime. The key is a weak pointer and a cleanup removes the entry when
// the program is collected: a policy reload or a rebuilt program does not
// leave its index behind. Sandbox trial programs bypass the cache.
var bareDeclIndexCache sync.Map // map[weak.Pointer[analysis.ProgramInfo]]map[string][]ast.PredicateSym

// declSymsForBareQuery returns the declared predicate symbols sharing the
// given symbol, building and caching the symbol index once per program.
// The matched set equals the linear scan it replaces; callers still use
// store.GetFacts plus atomToFact per arity, so results are unchanged.
func declSymsForBareQuery(info *analysis.ProgramInfo, symbol string) ([]ast.PredicateSym, bool) {
	if info == nil || info.Decls == nil {
		return nil, false
	}
	key := weak.Make(info)
	bySymbol, ok := loadBareDeclIndex(key)
	if !ok {
		built := make(map[string][]ast.PredicateSym, len(info.Decls))
		for pred := range info.Decls {
			built[pred.Symbol] = append(built[pred.Symbol], pred)
		}
		for _, syms := range built {
			sort.Slice(syms, func(i, j int) bool { return syms[i].Arity < syms[j].Arity })
		}
		if actual, loaded := bareDeclIndexCache.LoadOrStore(key, built); loaded {
			bySymbol, _ = actual.(map[string][]ast.PredicateSym)
		} else {
			bySymbol = built
			runtime.AddCleanup(info, func(k weak.Pointer[analysis.ProgramInfo]) { bareDeclIndexCache.Delete(k) }, key)
		}
	}
	syms := bySymbol[symbol]
	return syms, len(syms) > 0
}

func loadBareDeclIndex(key weak.Pointer[analysis.ProgramInfo]) (map[string][]ast.PredicateSym, bool) {
	cached, ok := bareDeclIndexCache.Load(key)
	if !ok {
		return nil, false
	}
	bySymbol, ok := cached.(map[string][]ast.PredicateSym)
	return bySymbol, ok
}

// =============================================================================
// QUERY METHODS
// =============================================================================

// Query retrieves facts for a predicate, optionally filtering by a pattern.
// Accepts either a bare predicate name (e.g., "user_intent") or a pattern with
// arguments (e.g., "selected_result(Atom, Priority, Source)" or "next_action(/generate_tool)").
//
// Pattern filtering follows Mangle term identity: variables are wildcards and
// constants match only constants of the same Mangle type and value. Ground
// structured literals use the same typed values as evaluated facts. A bare
// enumerable external predicate reads its registered provider when attached;
// other bare queries read the materialized kernel store.
func (k *RealKernel) Query(predicate string) ([]Fact, error) {
	return k.QueryContext(context.Background(), predicate)
}

// QueryContext lets pattern queries withdraw while waiting for the process-wide
// parser. Kernel lock acquisition, evaluation and external callbacks remain
// synchronous; this is not a hard wall-clock bound for arbitrary kernel work.
func (k *RealKernel) QueryContext(ctx context.Context, predicate string) ([]Fact, error) {
	return k.queryContext(ctx, predicate, nil)
}

// inspect receives the exact store atoms under exclusive kernel ownership.
// External results replace store rows and have no corresponding store atoms.
func (k *RealKernel) queryContext(ctx context.Context, predicate string, inspect func([]Fact, []ast.Atom) error) ([]Fact, error) {
	// A nil receiver is an error, not a crash. Query is reached through
	// interfaces (core.Kernel, world.FactQuerier, the shadow-mode querier), and
	// a nil *RealKernel stored in one of those is a NON-nil interface, so a
	// caller's `if k == nil` guard does not fire and ensureEvaluated
	// dereferences nil. Panicking there takes the whole agent down over a
	// wiring gap; returning an error lets the fail-closed paths — which are the
	// ones that ask a kernel whether something is safe — record a failed check
	// and refuse, which is what they are built to do.
	if k == nil {
		return nil, fmt.Errorf("query %q: kernel is nil", predicate)
	}
	if predicate == "" {
		return nil, fmt.Errorf("cannot query empty predicate string")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Parse before kernel ownership: a unit parser in another subsystem may
	// hold the shared ANTLR lock for seconds. A canceled pattern must never
	// fall back to a broader predicate-only read.
	queryPattern, err := parseQueryPatternDetailsContext(ctx, predicate)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	timer := logging.StartTimer(logging.CategoryKernel, "Query")
	// Suppress per-query debug logging for idle queries; only log at trace level

	// Lazy evaluation under singleflight; no lock-upgrade dance.
	if err := k.ensureEvaluated(); err != nil {
		return nil, err
	}
	lock, unlock := k.mu.RLock, k.mu.RUnlock
	if inspect != nil {
		lock, unlock = k.mu.Lock, k.mu.Unlock
	}
	lock()
	if !k.initialized && k.programInfo != nil {
		// Cleared kernel: the program survived but the EDB was wiped.
		// Re-evaluate lazily instead of erroring. A never-booted kernel
		// (no programInfo) has nothing to evaluate and still errors below.
		unlock()
		k.factsDirty.Store(true)
		if err := k.ensureEvaluated(); err != nil {
			return nil, err
		}
		lock()
	}
	defer unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	if !k.initialized {
		err := fmt.Errorf("kernel not initialized")
		logging.Get(logging.CategoryKernel).Error("Query: %v", err)
		return nil, err
	}
	if err := k.readableLocked(); err != nil {
		return nil, err
	}

	predicateName, hasPattern := queryPattern.predicate, queryPattern.hasPattern

	queryDeclExternal := false
	results := make([]Fact, 0)
	var atoms []ast.Atom
	collect := func(a ast.Atom) error {
		results = append(results, atomToFact(a))
		if inspect != nil {
			atoms = append(atoms, a)
		}
		return nil
	}

	// Get the predicate symbol from the program
	if k.programInfo == nil {
		logging.KernelDebug("Query: programInfo is nil, returning empty results")
		timer.Stop()
		return results, nil
	}

	// Find the predicate in the decls
	predicateFound := false
	collectBare := func(pred ast.PredicateSym) (int, error) {
		before := len(results)
		// Trace queries inspect materialized atoms and their recorded
		// support, rather than adding live-only rows to the proof slice.
		if inspect == nil && predicate == pred.Symbol {
			if rows, handled, err := k.queryBareEnumerableExternal(pred); handled {
				if err != nil {
					return 0, err
				}
				results = append(results, rows...)
				return len(rows), nil
			}
		}
		k.store.GetFacts(ast.NewQuery(pred), collect)
		return len(results) - before, nil
	}

	// Fast path: find predicate without iterating if we know the arity
	if hasPattern {
		pred := queryPattern.atom.Predicate
		if d, ok := k.programInfo.Decls[pred]; ok {
			predicateFound = true
			queryDeclExternal = d.IsExternal()
			k.store.GetFacts(queryPattern.atom, func(a ast.Atom) error {
				if atomMatchesQueryPattern(a, queryPattern.atom) {
					return collect(a)
				}
				return nil
			})
		}
	} else if k.sandbox {
		matchedDecls := 0
		for pred := range k.programInfo.Decls {
			if pred.Symbol == predicateName {
				predicateFound = true
				matchedDecls++
				perArityCount, err := collectBare(pred)
				if err != nil {
					return nil, err
				}
				logging.KernelDebug("Query: decl %s/%d -> %d facts", pred.Symbol, pred.Arity, perArityCount)
			}
		}
		logging.KernelDebug("Query: predicate=%s matchedDecls=%d totalResults=%d", predicateName, matchedDecls, len(results))
	} else {
		matchedDecls := 0
		if declSyms, found := declSymsForBareQuery(k.programInfo, predicateName); found {
			for _, pred := range declSyms {
				predicateFound = true
				matchedDecls++
				perArityCount, err := collectBare(pred)
				if err != nil {
					return nil, err
				}
				logging.KernelDebug("Query: decl %s/%d -> %d facts", pred.Symbol, pred.Arity, perArityCount)
			}
		}
		logging.KernelDebug("Query: predicate=%s matchedDecls=%d totalResults=%d", predicateName, matchedDecls, len(results))
	}

	if vsFacts, handled, verr := k.queryExternalVirtualStore(queryPattern.atom, queryDeclExternal); handled {
		if verr != nil {
			return nil, verr
		}
		results = vsFacts
		atoms = nil
	}

	if !predicateFound {
		// Upgraded from Debug to Warn: missing predicates may indicate
		// schema drift or missing declarations, which can cause silent bugs.
		logging.Get(logging.CategoryKernel).Warn("Query: predicate '%s' not found in declarations", predicateName)
	}

	// JIT-related predicate debugging - log at INFO level for visibility
	jitPredicates := map[string]bool{
		"selected_atom": true, "is_mandatory": true, "mandatory_atom": true,
		"prohibited_atom": true, "compilation_valid": true, "candidate_atom": true,
	}
	if jitPredicates[predicateName] {
		logging.Kernel("JIT-Query: %s found=%v results=%d", predicateName, predicateFound, len(results))
	}

	elapsed := timer.Stop()
	if len(results) > 0 {
		logging.KernelDebug("Query: predicate=%s returned %d results", predicate, len(results))
	}
	logging.Audit().KernelQuery(predicate, len(results), elapsed.Milliseconds())
	if inspect != nil {
		if err := inspect(results, atoms); err != nil {
			return nil, err
		}
	}
	return results, nil
}

// parseQueryPatternDetails preserves the parsed Mangle atom so filtering can
// happen before conversion to the public Fact view. Fact's plain Go strings do
// not preserve the distinction between Name and String constants.
// Unparseable patterns retain the historical predicate-only fallback.
type parsedQueryPattern struct {
	predicate  string
	atom       ast.Atom
	hasPattern bool
}

func parseQueryPatternDetails(query string) parsedQueryPattern {
	parsed, _ := parseQueryPatternDetailsContext(context.Background(), query)
	return parsed
}

func parseQueryPatternDetailsContext(ctx context.Context, query string) (parsedQueryPattern, error) {
	parsed := parsedQueryPattern{predicate: query}
	if strings.Index(query, "(") > 0 {
		parsed.predicate = barePredicate(query)
		atomText := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(query), "?"))
		if atom, err := mangle.ParseAtomContext(ctx, atomText); err == nil {
			normalizeGroundQueryLiterals(atom.Args)
			parsed.predicate = atom.Predicate.Symbol
			parsed.atom = atom
			parsed.hasPattern = true
		} else if ctxErr := ctx.Err(); ctxErr != nil {
			return parsedQueryPattern{}, ctxErr
		}
	}
	return parsed, nil
}

// The parser represents structured literals as constructor applications, but
// evaluation stores them as constants. Convert them before the store hashes
// the query arguments. Keep unsupported expressions as exact pattern terms.
func normalizeGroundQueryLiterals(args []ast.BaseTerm) {
	for i, arg := range args {
		constructor, ok := arg.(ast.ApplyFn)
		if !ok || !isGroundQueryConstructor(constructor) {
			continue
		}
		if value, err := functional.EvalApplyFn(constructor, nil); err == nil {
			args[i] = value
		}
	}
}

func isGroundQueryConstructor(constructor ast.ApplyFn) bool {
	switch constructor.Function.Symbol {
	case symbols.List.Symbol, symbols.Map.Symbol, symbols.Struct.Symbol, symbols.Pair.Symbol:
	default:
		return false
	}
	for _, arg := range constructor.Args {
		switch term := arg.(type) {
		case ast.Constant:
		case ast.ApplyFn:
			if !isGroundQueryConstructor(term) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// atomMatchesQueryPattern filters before converting to Fact. Public Fact
// readback intentionally represents both Mangle names and strings as Go
// strings, so filtering after atomToFact would erase the distinction between
// /alice and "alice". Repeated named variables must also bind to the same
// typed term. The fact store treats each variable position as a wildcard.
func atomMatchesQueryPattern(atom, pattern ast.Atom) bool {
	if atom.Predicate != pattern.Predicate || len(atom.Args) != len(pattern.Args) {
		return false
	}
	for i, patternArg := range pattern.Args {
		if variable, ok := patternArg.(ast.Variable); ok {
			if variable.Symbol != "_" {
				for earlier, term := range pattern.Args[:i] {
					if variable.Equals(term) && !atom.Args[earlier].Equals(atom.Args[i]) {
						return false
					}
				}
			}
			continue
		}
		if !patternArg.Equals(atom.Args[i]) {
			return false
		}
	}
	return true
}

// QueryCallback retrieves facts for a predicate and invokes the callback for each fact.
// This allows streaming processing and avoids O(N) memory allocation for large result sets.
// Like Query, it accepts an optional pattern (e.g., "code_defines(/file.go, X)").
func (k *RealKernel) QueryCallback(predicate string, cb func(Fact) error) error {
	// Nil receiver is an error, not a crash (see Query for the interface-trap rationale).
	if k == nil {
		return fmt.Errorf("queryCallback %q: kernel is nil", predicate)
	}
	timer := logging.StartTimer(logging.CategoryKernel, "QueryCallback")
	logging.KernelDebug("QueryCallback: predicate=%s", predicate)

	if err := k.ensureEvaluated(); err != nil {
		return err
	}
	k.mu.RLock()
	if !k.initialized && k.programInfo != nil {
		// Cleared kernel: the program survived but the EDB was wiped.
		// Re-evaluate lazily instead of erroring. A never-booted kernel
		// (no programInfo) has nothing to evaluate and still errors below.
		k.mu.RUnlock()
		k.factsDirty.Store(true)
		if err := k.ensureEvaluated(); err != nil {
			return err
		}
		k.mu.RLock()
	}
	defer k.mu.RUnlock()

	if !k.initialized {
		err := fmt.Errorf("kernel not initialized")
		logging.Get(logging.CategoryKernel).Error("QueryCallback: %v", err)
		return err
	}
	if err := k.readableLocked(); err != nil {
		return err
	}

	queryPattern := parseQueryPatternDetails(predicate)
	predicateName, hasPattern := queryPattern.predicate, queryPattern.hasPattern

	if k.programInfo == nil {
		logging.KernelDebug("QueryCallback: programInfo is nil, returning")
		timer.Stop()
		return nil
	}

	// Find the predicate in the decls
	predicateFound := false
	queryDeclExternal := false
	count := 0

	if hasPattern {
		pred := queryPattern.atom.Predicate
		if d, ok := k.programInfo.Decls[pred]; ok {
			predicateFound = true
			queryDeclExternal = d.IsExternal()
			// Resolve the authoritative source BEFORE any user callback runs.
			// For an external the live VirtualStore is truth and stored rows are
			// eval-cache artifacts (see queryExternalVirtualStore): streaming the
			// cache rows through cb first would hand callers stale data, and a
			// callback that already fired cannot be deduplicated or retracted —
			// a provider failure must surface with zero callbacks made.
			vsFacts, vsHandled, verr := k.queryExternalVirtualStore(queryPattern.atom, queryDeclExternal)
			if vsHandled {
				// Live rows supersede stored rows; the eval cache is skipped.
				if verr != nil {
					timer.Stop()
					return verr
				}
				for _, f := range vsFacts {
					if err := cb(f); err != nil {
						timer.Stop()
						return err
					}
					count++
				}
			} else {
				if err := k.store.GetFacts(queryPattern.atom, func(a ast.Atom) error {
					if !atomMatchesQueryPattern(a, queryPattern.atom) {
						return nil
					}
					fact := atomToFact(a)
					if err := cb(fact); err != nil {
						return err
					}
					count++
					return nil
				}); err != nil {
					timer.Stop()
					return err
				}
			}
		}
	} else {
		stream := func(pred ast.PredicateSym) error {
			predicateFound = true
			if predicate == pred.Symbol {
				if rows, handled, err := k.queryBareEnumerableExternal(pred); handled {
					if err != nil {
						return err
					}
					for _, row := range rows {
						if err := cb(row); err != nil {
							return err
						}
						count++
					}
					return nil
				}
			}
			return k.store.GetFacts(ast.NewQuery(pred), func(a ast.Atom) error {
				if err := cb(atomToFact(a)); err != nil {
					return err
				}
				count++
				return nil
			})
		}
		if k.sandbox {
			for pred := range k.programInfo.Decls {
				if pred.Symbol == predicateName {
					if err := stream(pred); err != nil {
						timer.Stop()
						return err
					}
				}
			}
		} else {
			declSyms, _ := declSymsForBareQuery(k.programInfo, predicateName)
			for _, pred := range declSyms {
				if err := stream(pred); err != nil {
					timer.Stop()
					return err
				}
			}
		}
	}

	if !predicateFound {
		logging.Get(logging.CategoryKernel).Warn("QueryCallback: predicate '%s' not found in declarations", predicateName)
	}

	elapsed := timer.Stop()
	logging.KernelDebug("QueryCallback: predicate=%s processed %d results", predicate, count)
	logging.Audit().KernelQuery(predicate, count, elapsed.Milliseconds())
	return nil
}

// queryBareEnumerableExternal turns a bare name into a live enumeration
// only when both the declaration and the registered provider accept no inputs.
func (k *RealKernel) queryBareEnumerableExternal(pred ast.PredicateSym) ([]Fact, bool, error) {
	if k.virtualStore == nil || !canEnumerateExternalPredicate(pred, k.programInfo.Decls[pred]) {
		return nil, false, nil
	}
	return k.queryExternalVirtualStore(ast.NewQuery(pred), true)
}

// queryExternalVirtualStore resolves a direct query for an external predicate
// through the attached VirtualStore. External predicates are computed on
// demand, never stored: without this a direct query for one always answers
// empty even with an adapter wired, and the Mangle-World bridge only fires
// during rule evaluation. Live results supersede store rows: any stored atoms
// for an external are eval-cache artifacts that predate the call.
//
// handled=false means "not an external call": the caller falls back to its
// store rows. Callers must hold at least k.mu.RLock (for the virtualStore
// pointer read). External handlers must not call back into kernel.Query
// for external predicates: concurrent queries share one kernel, so no
// counter can tell nesting from parallelism — nesting would recurse.
// No handler does this today (audited); if one ever must, thread an
// explicit depth token through the handler chain.
func (k *RealKernel) queryExternalVirtualStore(pattern ast.Atom, isExternal bool) ([]Fact, bool, error) {
	if !isExternal || k.virtualStore == nil {
		return nil, false, nil
	}
	vsAtoms, err := k.virtualStore.Get(pattern)
	if err != nil {
		return nil, true, err
	}
	vsFacts := make([]Fact, 0, len(vsAtoms))
	for _, a := range vsAtoms {
		if atomMatchesQueryPattern(a, pattern) {
			vsFacts = append(vsFacts, atomToFact(a))
		}
	}
	return vsFacts, true, nil
}

// QueryAll retrieves all derived facts organized by predicate.
func (k *RealKernel) QueryAll() (map[string][]Fact, error) {
	// Nil receiver is an error, not a crash (see Query for the interface-trap rationale).
	if k == nil {
		return nil, fmt.Errorf("queryAll: kernel is nil")
	}
	timer := logging.StartTimer(logging.CategoryKernel, "QueryAll")
	logging.KernelDebug("QueryAll: retrieving all derived facts")

	if err := k.ensureEvaluated(); err != nil {
		return nil, err
	}
	k.mu.RLock()
	if !k.initialized && k.programInfo != nil {
		// Cleared kernel: the program survived but the EDB was wiped.
		// Re-evaluate lazily instead of erroring. A never-booted kernel
		// (no programInfo) has nothing to evaluate and still errors below.
		k.mu.RUnlock()
		k.factsDirty.Store(true)
		if err := k.ensureEvaluated(); err != nil {
			return nil, err
		}
		k.mu.RLock()
	}
	defer k.mu.RUnlock()

	if !k.initialized {
		err := fmt.Errorf("kernel not initialized")
		logging.Get(logging.CategoryKernel).Error("QueryAll: %v", err)
		return nil, err
	}
	if err := k.readableLocked(); err != nil {
		return nil, err
	}

	results := make(map[string][]Fact)

	if k.programInfo == nil {
		logging.KernelDebug("QueryAll: programInfo is nil, returning empty results")
		timer.Stop()
		return results, nil
	}

	// Iterate through all declared predicates
	totalFacts := 0
	for pred := range k.programInfo.Decls {
		predName := pred.Symbol
		if _, ok := results[predName]; !ok {
			results[predName] = make([]Fact, 0)
		}

		k.store.GetFacts(ast.NewQuery(pred), func(a ast.Atom) error {
			fact := atomToFact(a)
			results[predName] = append(results[predName], fact)
			totalFacts++
			return nil
		})
	}

	timer.Stop()
	logging.KernelDebug("QueryAll: returned %d predicates with %d total facts", len(results), totalFacts)
	return results, nil
}

// GetDerivedFacts returns all derived facts organized by predicate (alias for QueryAll).
func (k *RealKernel) GetDerivedFacts() (map[string][]Fact, error) {
	return k.QueryAll()
}

// =============================================================================
// PARSING HELPERS
// =============================================================================

// ParseSingleFact parses one ground fact from period-terminated Mangle source.
func ParseSingleFact(content string) (Fact, error) {
	atom, err := parseSingleFactAtom(content)
	if err != nil {
		return Fact{}, err
	}
	return groundSourceFact(atom)
}

// atomToFact converts a Mangle AST Atom back to our Fact type.
func atomToFact(a ast.Atom) Fact {
	args := make([]any, len(a.Args))
	for i, term := range a.Args {
		args[i] = baseTermToValue(term)
	}
	return Fact{
		Predicate: a.Predicate.Symbol,
		Args:      args,
	}
}

// baseTermToValue extracts the Go value from a Mangle BaseTerm.
func baseTermToValue(term ast.BaseTerm) any {
	switch t := term.(type) {
	case ast.Constant:
		switch t.Type {
		case ast.NameType:
			return t.Symbol
		case ast.StringType:
			return t.Symbol
		case ast.BytesType:
			return t.Symbol
		case ast.NumberType:
			return t.NumValue
		case ast.Float64Type:
			val, _ := t.Float64Value()
			return val
		case ast.ListShape, ast.MapShape, ast.PairShape, ast.StructShape, ast.TimeType, ast.DurationType:
			// Composite constants keep their value in struct fields, not
			// Symbol: reading Symbol yields "" and silently drops lists,
			// maps, and times crossing the Facts boundary. String()
			// renders them (e.g. ["depA", "depB"]).
			return t.String()
		default:
			// DEFENSIVE: Log unknown constant types to catch new AST types early
			logging.Kernel("baseTermToValue: unknown constant type %v, using Symbol fallback", t.Type)
			return t.Symbol
		}
	case ast.Variable:
		return fmt.Sprintf("?%s", t.Symbol)
	default:
		return fmt.Sprintf("%v", term)
	}
}

// ParseFactString parses one undotted Mangle atom or query pattern. A top-level
// variable is represented as "?Name" for callers that map query bindings.
func ParseFactString(factStr string) (Fact, error) {
	atom, err := parseSingleFactAtom(factStr + ".")
	if err != nil {
		return Fact{}, err
	}
	fact := atomToFact(atom)
	for i, term := range atom.Args {
		if c, ok := term.(ast.Constant); ok && c.Type == ast.StringType && strings.HasPrefix(c.Symbol, "?") {
			fact.Args[i] = types.MangleString(c.Symbol)
		}
	}
	return fact, nil
}

// ParseGroundFactString parses one undotted Mangle fact for assertion or exact
// retraction. Use ParseSingleFact for source that includes its final period.
func ParseGroundFactString(factStr string) (Fact, error) {
	return ParseSingleFact(factStr + ".")
}

func parseSingleFactAtom(content string) (ast.Atom, error) {
	if strings.TrimSpace(content) == "" || strings.TrimSpace(content) == "." {
		return ast.Atom{}, fmt.Errorf("cannot parse empty fact string")
	}
	parsed, err := parseUnit(strings.NewReader(content))
	if err != nil {
		return ast.Atom{}, fmt.Errorf("failed to parse fact string: %w", err)
	}
	if !onlyImplicitPackageDecl(parsed.Decls) || len(parsed.Clauses) != 1 {
		return ast.Atom{}, fmt.Errorf("expected one fact without declarations")
	}
	clause := parsed.Clauses[0]
	if clause.Premises != nil || clause.Transform != nil || clause.HeadTime != nil {
		return ast.Atom{}, fmt.Errorf("expected one fact without a rule body or temporal annotation")
	}
	return clause.Head, nil
}

// The pinned parser emits an unnamed Package declaration even for bare rows.
func onlyImplicitPackageDecl(decls []ast.Decl) bool {
	return len(decls) == 1 && decls[0].DeclaredAtom.Predicate == symbols.Package &&
		len(decls[0].Descr) == 1 && decls[0].Descr[0].Equals(ast.NewAtom("name", ast.String("")))
}

// ParseFactsFromString extracts ground facts from a Mangle unit in source
// order. Rules are left to the program loader. A malformed or unrepresentable
// fact aborts the whole read.
func ParseFactsFromString(content string) ([]Fact, error) {
	return parseGroundSourceFacts(content, true)
}

func parseGroundSourceFacts(content string, skipRules bool) ([]Fact, error) {
	parsed, err := parseUnit(strings.NewReader(content))
	if err != nil {
		return nil, fmt.Errorf("failed to parse facts: %w", err)
	}
	if !skipRules && !onlyImplicitPackageDecl(parsed.Decls) {
		return nil, fmt.Errorf("expected rows without declarations")
	}
	facts := make([]Fact, 0, len(parsed.Clauses))
	for _, clause := range parsed.Clauses {
		if clause.Premises != nil || clause.Transform != nil {
			if skipRules {
				continue
			}
			return nil, fmt.Errorf("%s: expected a ground fact without a rule body", clause.Head.Predicate.Symbol)
		}
		if clause.HeadTime != nil {
			return nil, fmt.Errorf("%s: Fact cannot represent a temporal annotation", clause.Head.Predicate.Symbol)
		}
		fact, err := groundSourceFact(clause.Head)
		if err != nil {
			return nil, err
		}
		facts = append(facts, fact)
	}
	return facts, nil
}

func groundSourceFact(atom ast.Atom) (Fact, error) {
	if !types.IsFactPredicateName(atom.Predicate.Symbol) {
		return Fact{}, fmt.Errorf("invalid Fact predicate %q", atom.Predicate.Symbol)
	}
	fact := Fact{Predicate: atom.Predicate.Symbol, Args: make([]any, len(atom.Args))}
	for i, term := range atom.Args {
		c, err := groundSourceConstant(term)
		if err == nil {
			fact.Args[i], err = groundSourceValue(c)
		}
		if err != nil {
			return Fact{}, fmt.Errorf("%s argument %d: %w", fact.Predicate, i+1, err)
		}
	}
	return fact, nil
}

func groundSourceConstant(term ast.BaseTerm) (ast.Constant, error) {
	switch term := term.(type) {
	case ast.Constant:
		return term, nil
	case ast.ApplyFn:
		// Resolve arguments explicitly so nested expressions apply the same
		// groundness and timestamp-range checks before the evaluator sees them.
		args := make([]ast.BaseTerm, len(term.Args))
		for i, arg := range term.Args {
			value, err := groundSourceConstant(arg)
			if err != nil {
				return ast.Constant{}, err
			}
			args[i] = value
		}
		term.Args = args
		switch term.Function.Symbol {
		case symbols.TimeNow.Symbol, symbols.TimeParseCivil.Symbol:
			return ast.Constant{}, fmt.Errorf("unsupported ground source function %s", term.Function.Symbol)
		case symbols.TimeParseRFC3339.Symbol:
			if len(args) != 1 {
				return ast.Constant{}, fmt.Errorf("%s requires one argument", term.Function.Symbol)
			}
			text, err := args[0].(ast.Constant).StringValue()
			if err != nil {
				return ast.Constant{}, err
			}
			value, err := time.Parse(time.RFC3339, text)
			if err != nil {
				return ast.Constant{}, err
			}
			nanos := value.UnixNano()
			if !time.Unix(0, nanos).Equal(value) {
				return ast.Constant{}, fmt.Errorf("timestamp is outside the signed Unix nanosecond range")
			}
			return ast.Time(nanos), nil
		}
		return functional.EvalApplyFn(term, nil)
	default:
		return ast.Constant{}, fmt.Errorf("expected a ground Mangle value, got %v", term)
	}
}

func groundSourceValue(c ast.Constant) (any, error) {
	switch c.Type {
	case ast.NameType:
		return types.MangleAtom(c.Symbol), nil
	case ast.StringType:
		if types.MangleConstantFromString(c.Symbol).Type == ast.NameType {
			return types.MangleString(c.Symbol), nil
		}
		return c.Symbol, nil
	case ast.NumberType:
		return c.NumValue, nil
	case ast.Float64Type:
		value, _ := c.Float64Value()
		if math.IsNaN(value) || math.IsInf(value, 0) {
			return nil, fmt.Errorf("nonfinite Mangle float %v", value)
		}
		return value, nil
	case ast.TimeType:
		return time.Unix(0, c.NumValue).UTC(), nil
	case ast.DurationType:
		return time.Duration(c.NumValue), nil
	default:
		return nil, fmt.Errorf("Fact cannot represent Mangle constant type %v", c.Type)
	}
}
