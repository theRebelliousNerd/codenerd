// Package mangle provides a production-grade Mangle engine wrapper
// (codeberg.org/TauCeti/mangle-go).
// Adapted from code-graph-mcp-server for the Cortex 1.5.0 Neuro-Symbolic Architecture.
package mangle

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"

	"codenerd/internal/logging"
	"codenerd/internal/types"

	"codeberg.org/TauCeti/mangle-go/analysis"
	"codeberg.org/TauCeti/mangle-go/ast"
	_ "codeberg.org/TauCeti/mangle-go/builtin"
	mengine "codeberg.org/TauCeti/mangle-go/engine"
	"codeberg.org/TauCeti/mangle-go/factstore"
	_ "codeberg.org/TauCeti/mangle-go/packages"
	"codeberg.org/TauCeti/mangle-go/parse"
	"codeberg.org/TauCeti/mangle-go/unionfind"
)

// Config holds Mangle engine configuration.
type Config struct {
	FactLimit         int    `json:"fact_limit"`
	DerivedFactsLimit int    `json:"derived_facts_limit"` // Gas limit for inference (0 = unlimited)
	QueryTimeout      int    `json:"query_timeout"`       // seconds
	AutoEval          bool   `json:"auto_eval"`
	SchemaPath        string `json:"schema_path"`
	PolicyPath        string `json:"policy_path"`
}

// DefaultConfig returns production defaults.
func DefaultConfig() Config {
	return Config{
		FactLimit:         100000,
		DerivedFactsLimit: 100000, // Gas limit for inference
		QueryTimeout:      30,

		AutoEval: os.Getenv("MANGLE_AUTO_EVAL") != "0", // Default to true, disable with "0"
	}
}

// ErrDerivedFactsLimitExceeded is returned when inference exceeds the gas limit.
var ErrDerivedFactsLimitExceeded = fmt.Errorf("derived facts limit exceeded (inference gas limit)")

// ErrDerivedStateNotReady means a failed mutation/evaluation requires recovery
// before rule conclusions can be read as a current materialization.
var ErrDerivedStateNotReady = fmt.Errorf("derived state not ready")

// errNoSchemas is the sentinel error for operations attempted before schema loading.
var errNoSchemas = fmt.Errorf("no schemas loaded; call LoadSchema first")

// Engine wraps the production-grade Mangle engine.
// Implements the Hollow Kernel pattern from Cortex 1.5.0 Section 2.1.
type Engine struct {
	config Config

	// mu guards the store as well as every other field: a writer (assert,
	// remove, evaluate, clear) holds it exclusively for the whole change, and
	// a reader holds it shared for the whole scan, so a reader never sees a
	// half-evaluated fixpoint. The store itself is not wrapped in
	// factstore.ConcurrentFactStore: evaluation runs inside the exclusive
	// lock, and a merge lattice replaces a row (Remove, Add) from inside the
	// store's own GetFacts callback, which a read-locked wrapper turns into a
	// self-deadlock (TestEngine_LatticeEvaluates).
	mu              sync.RWMutex
	store           factstore.FactStoreWithRemove
	programInfo     *analysis.ProgramInfo
	strata          []analysis.Nodeset       // Cached stratification from last rebuildProgramLocked
	predToStratum   map[ast.PredicateSym]int // Cached predicate-to-stratum mapping
	queryContext    *mengine.QueryContext
	predicateIndex  map[string]ast.PredicateSym
	schemaFragments []parse.SourceUnit
	factCount       int
	derivedCount    int // Tracks derived facts for gas limit enforcement
	factLimitWarned bool
	autoEval        bool
	persistence     Persistence
	fileFacts       map[string][]ast.Atom
	lastUpdate      time.Time // Last mutation of the store (base or derived); zero before any

	// Exact re-derivation (engine_rederive.go): the program's rule graph, what
	// changed since the last evaluation, and the base facts asserted into
	// rule-head predicates, which clearing their derived atoms must keep.
	rules          ruleGraph
	dirtyPreds     map[string]struct{}
	dirtyRemoval   bool
	dirtyAll       bool
	idbBase        map[ast.PredicateSym]factstore.SimpleInMemoryStore
	derivedReadErr error // Cleared only by successful evaluation or Clear/Reset.
	proofRevision  uint64

	// work counts how often the engine analyzed its program and ran it to
	// fixpoint; WorkCounts reports it so a caller's batching is checkable.
	work WorkCounts
}

// WorkCounts is how much whole-program work an Engine has done: program
// analyses (schema loads) and fixpoint evaluations.
type WorkCounts struct {
	ProgramBuilds int
	Evaluations   int
}

// WorkCounts reports the engine's analysis and evaluation counts so far.
func (e *Engine) WorkCounts() WorkCounts {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.work
}

// Fact represents a single fact in the knowledge graph.
type Fact struct {
	Predicate string    `json:"predicate"`
	Args      []any     `json:"args"`
	Line      int       `json:"line,omitzero"`
	Timestamp time.Time `json:"timestamp"`
}

// String returns the Datalog representation of the fact.
func (f Fact) String() string {
	args := make([]string, 0, len(f.Args))
	for _, arg := range f.Args {
		switch v := arg.(type) {
		case types.MangleAtom:
			args = append(args, string(v))
		case types.MangleString:
			args = append(args, fmt.Sprintf("%q", string(v)))
		case string:
			// Note: this HasPrefix check is intentionally looser than
			// types.Fact's isValidMangleNameConstant (which validates
			// via ast.Name and rejects "//", deep paths, etc.). The
			// two are independent implementations of the same
			// name-vs-string decision; leave as-is to avoid a
			// behavioural change callers may depend on.
			if strings.HasPrefix(v, "/") {
				args = append(args, v)
			} else {
				args = append(args, fmt.Sprintf("%q", v))
			}
		case int:
			args = append(args, fmt.Sprintf("%d", v))
		case int64:
			args = append(args, fmt.Sprintf("%d", v))
		case float64:
			args = append(args, fmt.Sprintf("%f", v))
		case bool:
			if v {
				args = append(args, "/true")
			} else {
				args = append(args, "/false")
			}
		default:
			args = append(args, fmt.Sprintf("%v", v))
		}
	}
	return fmt.Sprintf("%s(%s).", f.Predicate, strings.Join(args, ", "))
}

// QueryResult represents the result of a Mangle query.
type QueryResult struct {
	Bindings []map[string]any `json:"bindings"`
	Duration time.Duration    `json:"duration"`
}

// Stats contains engine statistics.
type Stats struct {
	TotalFacts      int            `json:"total_facts"`
	PredicateCounts map[string]int `json:"predicate_counts"`
	LastUpdate      time.Time      `json:"last_update"`
}

// Persistence describes the minimal durability operations the engine relies on.
type Persistence interface {
	ReplaceFactsForFile(ctx context.Context, file string, facts []Fact, contentHash string) error
	LoadFacts(ctx context.Context) ([]Fact, error)
	GetFileStates(ctx context.Context) (map[string]string, error)
}

// newBaseStore indexes every argument position. The unindexed store answers a
// premise with a bound argument by scanning every row of the predicate, so each
// join is a nested loop: orientation spent over an hour in Evaluate on a
// 4,000-document repository (2026-09-29). The engine's own semi-naive delta
// stores and the core kernel's large evaluations use the same indexed store
// (internal/core/kernel_eval.go, newEvaluationFactStore).
func newBaseStore() factstore.FactStoreWithRemove {
	return factstore.NewMultiIndexedArrayInMemoryStore()
}

// NewEngine creates a new Mangle engine instance.
func NewEngine(cfg Config, persistence Persistence) (*Engine, error) {
	return &Engine{
		config:         cfg,
		store:          newBaseStore(),
		predicateIndex: make(map[string]ast.PredicateSym),
		autoEval:       cfg.AutoEval,
		persistence:    persistence,
		fileFacts:      make(map[string][]ast.Atom),
	}, nil
}

// GetPersistence returns the configured persistence layer.
func (e *Engine) GetPersistence() Persistence {
	return e.persistence
}

// ToggleAutoEval enables or disables automatic rule evaluation after fact insertion.
// When disabled, facts are inserted but rules are not re-evaluated until RecomputeRules is called.
func (e *Engine) ToggleAutoEval(enabled bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.autoEval = enabled
}

// RecomputeRules forces a re-evaluation of all rules against the current fact store.
// Useful when auto-eval is disabled for bulk insertion.
func (e *Engine) RecomputeRules() error {
	e.mu.Lock()
	defer e.mu.Unlock()

	if e.programInfo == nil {
		return errNoSchemas
	}

	logging.Kernel("Starting Mangle rule recomputation...")
	done := make(chan struct{})
	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		start := time.Now()
		for {
			select {
			case <-ticker.C:
				logging.KernelDebug("...still recomputing rules (%v elapsed)...", time.Since(start).Round(time.Second))
			case <-done:
				return
			}
		}
	}()

	// Use EvalProgramWithStats for visibility with gas limit enforcement
	stats, err := e.rederiveLocked()
	close(done)

	if err != nil {
		logging.Get(logging.CategoryKernel).Error("Rule recomputation failed: %v", err)
		return err
	}

	logging.Kernel("Recomputation complete. Stats: %+v", stats)
	return nil
}

// evalWithGasLimit wraps EvalStratifiedProgramWithStats with derived facts gas limit enforcement.
// This prevents runaway inference from exhausting memory.
// Uses pre-computed strata from rebuildProgramLocked() for proper stratified evaluation.
func (e *Engine) evalWithGasLimit() (mengine.Stats, error) {
	if e.strata == nil || e.predToStratum == nil {
		return mengine.Stats{}, fmt.Errorf("stratification not computed; call LoadSchema first")
	}

	e.work.Evaluations++
	// Count facts before evaluation
	beforeCount := e.store.EstimateFactCount()

	// Build eval options
	var opts []mengine.EvalOption
	if e.config.DerivedFactsLimit > 0 {
		opts = append(opts, mengine.WithCreatedFactLimit(e.config.DerivedFactsLimit))
	}

	// Native :string:contains is used instead of custom string_contains external predicate.

	// Run stratified evaluation (replaces deprecated EvalProgramWithStats)
	stats, err := mengine.EvalStratifiedProgramWithStats(e.programInfo, e.strata, e.predToStratum, e.store, opts...)
	if err != nil {
		return mengine.Stats{}, err
	}

	// Telemetry: track derived facts for monitoring
	afterCount := e.store.EstimateFactCount()
	derivedThisRound := afterCount - beforeCount
	if derivedThisRound < 0 {
		derivedThisRound = 0
	}
	e.derivedCount += derivedThisRound
	if derivedThisRound > 0 {
		e.lastUpdate = time.Now()
	}

	if derivedThisRound > 0 {
		logging.KernelDebug("Evaluation derived %d new facts (total derived: %d, limit: %d)",
			derivedThisRound, e.derivedCount, e.config.DerivedFactsLimit)
		// Only fire Info-level inference when the round is substantial.
		// Per-iteration Info noise was drowning the kernel log: every OODA
		// tick (often many per second) emitted at least one Info line even
		// when only 1-2 facts were derived. Threshold chosen to surface
		// large derivation cascades while keeping the steady state quiet.
		if derivedThisRound >= 100 {
			logging.Get(logging.CategoryKernel).Info("Mangle Inference: +%d facts, total %d", derivedThisRound, e.derivedCount)
		}
	}

	return stats, nil
}

// GetDerivedFactCount returns the current count of derived facts (for monitoring).
func (e *Engine) GetDerivedFactCount() int {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.derivedCount
}

// ResetDerivedFactCount resets the derived fact counter (e.g., at session start).
func (e *Engine) ResetDerivedFactCount() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.derivedCount = 0
	logging.KernelDebug("Derived fact counter reset to 0")
}

// LoadSchema loads and compiles a Mangle schema file (.mg).
func (e *Engine) LoadSchema(path string) error {
	logging.KernelDebug("Loading schema file: %s", path)
	data, err := os.ReadFile(path)
	if err != nil {
		logging.Get(logging.CategoryKernel).Error("Failed to read schema file %s: %v", path, err)
		return fmt.Errorf("failed to read schema file %s: %w", path, err)
	}

	return e.LoadSchemaString(string(data))
}

// LoadSchemaString loads and compiles a Mangle schema from string.
func (e *Engine) LoadSchemaString(schema string) error {
	unit, err := ParseUnit(bytes.NewReader([]byte(schema)))
	if err != nil {
		logging.Get(logging.CategoryKernel).Error("Failed to parse schema: %v", err)
		return fmt.Errorf("failed to parse schema: %w", err)
	}
	logging.KernelDebug("Parsed schema: %d clauses, %d declarations", len(unit.Clauses), len(unit.Decls))

	e.mu.Lock()
	defer e.mu.Unlock()

	e.schemaFragments = append(e.schemaFragments, unit)
	if err := e.rebuildProgramLocked(); err != nil {
		// Fail closed: drop the fragment that did not analyze so a bad schema
		// cannot poison every later rebuild.
		e.schemaFragments = e.schemaFragments[:len(e.schemaFragments)-1]
		return fmt.Errorf("failed to analyze schema: %w", err)
	}

	return nil
}

// SchemaSource is one named schema text for LoadSchemaSources. Name only
// labels errors.
type SchemaSource struct {
	Name    string
	Content string
}

// LoadSchemaSources parses every source, then analyzes and stratifies the
// whole program once. LoadSchemaString in a loop analyzes the growing program
// once per fragment; an engine assembled from several files pays that cost
// N times for one program. Admission is all-or-nothing: if any source fails to
// parse, or the combined program fails analysis, none of them is kept.
func (e *Engine) LoadSchemaSources(sources ...SchemaSource) error {
	if len(sources) == 0 {
		return nil
	}
	units := make([]parse.SourceUnit, 0, len(sources))
	for _, src := range sources {
		unit, err := ParseUnit(bytes.NewReader([]byte(src.Content)))
		if err != nil {
			logging.Get(logging.CategoryKernel).Error("Failed to parse schema %s: %v", src.Name, err)
			return fmt.Errorf("failed to parse schema %s: %w", src.Name, err)
		}
		units = append(units, unit)
	}

	e.mu.Lock()
	defer e.mu.Unlock()

	kept := len(e.schemaFragments)
	e.schemaFragments = append(e.schemaFragments, units...)
	if err := e.rebuildProgramLocked(); err != nil {
		e.schemaFragments = e.schemaFragments[:kept]
		return fmt.Errorf("failed to analyze schema: %w", err)
	}
	return nil
}

// rebuildProgramLocked analyzes all loaded schema fragments and refreshes predicate indexes.
func (e *Engine) rebuildProgramLocked() error {
	if len(e.schemaFragments) == 0 {
		return errNoSchemas
	}

	var clauses []ast.Clause
	var decls []ast.Decl
	for _, fragment := range e.schemaFragments {
		clauses = append(clauses, fragment.Clauses...)
		decls = append(decls, fragment.Decls...)
	}

	unit := parse.SourceUnit{
		Clauses: clauses,
		Decls:   decls,
	}

	e.work.ProgramBuilds++
	programInfo, err := analysis.AnalyzeOneUnit(unit, nil)
	if err != nil {
		return err
	}

	var previousIdb map[ast.PredicateSym]struct{}
	if e.programInfo != nil {
		previousIdb = e.programInfo.IdbPredicates
	}

	// Cache stratification for EvalStratifiedProgramWithStats, layered
	// (strata_layers.go). Admission is atomic: nothing below is published until
	// the program has passed every check, so a rejected fragment leaves the
	// accepted program, strata, indexes, query context and rule graph as they were.
	strata, predToStratum, err := Stratify(programInfo)
	if err != nil {
		return fmt.Errorf("stratification failed: %w", err)
	}
	e.programInfo = programInfo
	e.strata = strata
	e.predToStratum = predToStratum

	e.predicateIndex = make(map[string]ast.PredicateSym, len(programInfo.Decls))

	predToDecl := make(map[ast.PredicateSym]*ast.Decl, len(programInfo.Decls))
	for sym, decl := range programInfo.Decls {
		e.predicateIndex[sym.Symbol] = sym
		predToDecl[sym] = decl
	}

	predToRules := make(map[ast.PredicateSym][]ast.Clause)
	for _, clause := range programInfo.Rules {
		predToRules[clause.Head.Predicate] = append(predToRules[clause.Head.Predicate], clause)
	}

	ctx := &mengine.QueryContext{
		PredToRules: predToRules,
		PredToDecl:  predToDecl,
		Store:       e.store,
	}

	e.queryContext = ctx
	e.adoptProgramLocked(previousIdb)
	return nil
}

// WarmFromPersistence hydrates the in-memory fact store from the persistence layer.
func (e *Engine) WarmFromPersistence(ctx context.Context) error {
	if e.persistence == nil || isNilPersistence(e.persistence) {
		return nil
	}

	facts, err := e.persistence.LoadFacts(ctx)
	if err != nil {
		return fmt.Errorf("load persisted facts: %w", err)
	}
	if len(facts) == 0 {
		return nil
	}

	e.mu.Lock()
	defer e.mu.Unlock()

	if e.programInfo == nil {
		return errNoSchemas
	}

	wasAuto := e.autoEval
	e.autoEval = false
	// Restore even when a fact fails to hydrate: returning early with
	// autoEval stuck off would silently stop all future derivation on an
	// engine the caller believes is live.
	defer func() { e.autoEval = wasAuto }()
	for _, fact := range facts {
		if err := e.insertFactLocked(fact); err != nil {
			return e.markFailedMutationLocked(fmt.Errorf("hydrate fact %s: %w", fact.Predicate, err))
		}
	}
	e.autoEval = wasAuto

	if e.autoEval {
		_, err := e.rederiveLocked()
		if err != nil {
			return fmt.Errorf("recompute rules after warm start: %w", err)
		}
	}

	return nil
}

// AddFact inserts a single fact into the knowledge graph.
func (e *Engine) AddFact(predicate string, args ...any) error {
	return e.AddFacts([]Fact{{Predicate: predicate, Args: args}})
}

// AddFacts inserts multiple facts (batched).
func (e *Engine) AddFacts(facts []Fact) error {
	return e.AddFactsContext(context.Background(), facts)
}

// AddFactsContext is the context-aware version of AddFacts (EngineSink interface).
//
// Cancellation is checked before acquiring the lock and between inserts. It is
// deliberately NOT checked around the rule-evaluation step: aborting a stratified
// re-evaluation partway would leave derived facts inconsistent with the EDB, and
// a partially-derived kernel is worse than a slow one.
//
// Facts inserted before cancellation are kept. Mangle facts are monotonic
// assertions rather than a transaction, and the caller cannot know how far the
// batch got, so rolling back would discard valid work; callers needing
// all-or-nothing should use a KernelTransaction.
func (e *Engine) AddFactsContext(ctx context.Context, facts []Fact) error {
	if len(facts) == 0 {
		return nil
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	logging.KernelDebug("Adding %d facts", len(facts))

	e.mu.Lock()
	defer e.mu.Unlock()

	if e.programInfo == nil {
		return errNoSchemas
	}

	for i, fact := range facts {
		// Check periodically rather than per-fact: ctx.Err() on every iteration
		// of a million-fact batch is measurable overhead for no added
		// responsiveness.
		if i%256 == 0 {
			if err := ctx.Err(); err != nil {
				logging.Get(logging.CategoryKernel).Warn("AddFactsContext cancelled after %d/%d facts: %v", i, len(facts), err)
				return e.markFailedMutationLocked(err)
			}
		}
		if err := e.insertFactLocked(fact); err != nil {
			logging.Get(logging.CategoryKernel).Error("Failed to insert fact %s: %v", fact.Predicate, err)
			return e.markFailedMutationLocked(err)
		}
	}

	if e.autoEval {
		_, err := e.rederiveLocked()
		if err != nil {
			logging.Get(logging.CategoryKernel).Error("Rule evaluation failed after fact insertion: %v", err)
		}
		return err
	}
	return nil
}

// ReplaceFactsForFile removes previously stored facts for a file before inserting new ones.
func (e *Engine) ReplaceFactsForFile(file string, facts []Fact) error {
	return e.replaceFactsForFileImpl(file, facts, "")
}

// ReplaceFactsForFileWithHash is like ReplaceFactsForFile but allows passing a content hash.
func (e *Engine) ReplaceFactsForFileWithHash(file string, facts []Fact, contentHash string) error {
	return e.replaceFactsForFileImpl(file, facts, contentHash)
}

// replaceFactsForFileImpl is the shared implementation for ReplaceFactsForFile variants.
func (e *Engine) replaceFactsForFileImpl(file string, facts []Fact, contentHash string) error {
	target := canonicalPath(file)

	e.mu.Lock()
	if e.programInfo == nil {
		e.mu.Unlock()
		return errNoSchemas
	}

	removed := e.removeFactsLocked(target)
	for _, fact := range facts {
		if err := e.insertFactLocked(fact); err != nil {
			err = e.markFailedMutationLocked(err)
			e.mu.Unlock()
			return err
		}
	}

	if removed > 0 && (e.config.FactLimit == 0 || float64(e.factCount) < float64(e.config.FactLimit)*0.7) {
		e.factLimitWarned = false
	}

	if e.autoEval {
		_, err := e.rederiveLocked()
		if err != nil {
			e.mu.Unlock()
			return err
		}
	}

	shouldPersist := e.persistence != nil && !isNilPersistence(e.persistence)
	e.mu.Unlock()

	if shouldPersist {
		if err := e.persistence.ReplaceFactsForFile(context.Background(), target, facts, contentHash); err != nil {
			return fmt.Errorf("persist facts for %s: %w", target, err)
		}
	}
	return nil
}

// Evaluate runs the program over the current store and materialises what it
// derives, including the facts written in the program itself.
//
// A fact written in a loaded .mg file is a clause of the program, not an
// entry in the store, until an evaluation runs. Proved 2026-09-11: the
// working policy's constants and a learned exemplar loaded from
// .nerd/mangle/learned.mg were both invisible to QueryFacts (and to Query,
// which then served derived predicates only; Query now also scans stored
// facts) until something evaluated, and the only exported ways to make that
// happen were fact insertion and ReplaceControlFacts(nil), neither of which
// says what it is doing.
func (e *Engine) Evaluate() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.programInfo == nil {
		return errNoSchemas
	}
	_, err := e.rederiveLocked()
	return err
}

// ReplaceControlFacts replaces every base fact of the named predicates with
// facts and re-derives from scratch.
//
// It exists for control facts whose first argument is not a file path.
// ReplaceFactsForFile keys facts by their first string argument, so a fact
// such as working_control(/no, 0) was never removed by it and every call
// accumulated one more. A stop derived from a fact that no longer exists
// stayed derived, so a working loop that once hit three failed rounds was
// stopped for that reason on every later round; the removal now clears what
// was derived downstream of the replaced predicates (rederiveLocked).
func (e *Engine) ReplaceControlFacts(facts []Fact, predicates ...string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.programInfo == nil {
		return errNoSchemas
	}
	for _, predicate := range predicates {
		sym, ok := e.predicateIndex[predicate]
		if !ok {
			return e.markFailedMutationLocked(fmt.Errorf("predicate %s is not declared in schemas", predicate))
		}
		e.removePredicateLocked(sym)
	}
	for _, fact := range facts {
		if err := e.insertFactLocked(fact); err != nil {
			return e.markFailedMutationLocked(err)
		}
	}
	// Always re-derive, even when autoEval is off. This method promises a
	// derived state that matches the facts it just replaced: honouring the
	// autoEval flag here would leave conclusions about the old facts standing
	// until someone happens to call RecomputeRules.
	if _, err := e.rederiveLocked(); err != nil {
		return err
	}
	return nil
}

// removePredicateLocked drops every stored base atom of one predicate.
func (e *Engine) removePredicateLocked(sym ast.PredicateSym) {
	var atoms []ast.Atom
	_ = e.store.GetFacts(ast.NewQuery(sym), func(atom ast.Atom) error {
		atoms = append(atoms, atom)
		return nil
	})
	for _, atom := range atoms {
		if e.store.Remove(atom) {
			if e.factCount > 0 {
				e.factCount--
			}
			e.forgetBaseLocked(atom)
			e.lastUpdate = time.Now()
		}
	}
	e.markDirtyLocked(true, sym.Symbol)
}

// isNilPersistence guards against typed nil persistence implementations.
func isNilPersistence(p Persistence) bool {
	if p == nil {
		return true
	}
	val := reflect.ValueOf(p)
	return val.Kind() == reflect.Pointer && val.IsNil()
}

func (e *Engine) insertFactLocked(fact Fact) error {
	if e.config.FactLimit > 0 && e.factCount >= e.config.FactLimit {
		return fmt.Errorf("fact limit exceeded: %d", e.config.FactLimit)
	}

	atom, err := e.factToAtomLocked(fact)
	if err != nil {
		return err
	}

	if e.store.Add(atom) {
		e.factCount++
		e.lastUpdate = time.Now()
		e.maybeWarnFactLimit()
		e.recordBaseLocked(atom)
		e.markDirtyLocked(false, atom.Predicate.Symbol)

		// Update reverse index if this fact applies to a file
		if len(atom.Args) > 0 {
			if str, ok := convertBaseTermToInterface(atom.Args[0]).(string); ok {
				target := canonicalPath(str)
				if target != "" {
					e.fileFacts[target] = append(e.fileFacts[target], atom)
				}
			}
		}
	}
	return nil
}

func (e *Engine) maybeWarnFactLimit() {
	if e.config.FactLimit == 0 || e.factLimitWarned {
		return
	}

	if e.config.FactLimit > 0 {
		utilization := float64(e.factCount) / float64(e.config.FactLimit)
		if utilization >= 0.85 {
			logging.Get(logging.CategoryKernel).Warn("Fact store is %.1f%% of configured capacity (%d / %d)", utilization*100, e.factCount, e.config.FactLimit)
			e.factLimitWarned = true
		}
	}
}

func (e *Engine) factToAtomLocked(fact Fact) (ast.Atom, error) {
	sym, ok := e.predicateIndex[fact.Predicate]
	if !ok {
		return ast.Atom{}, fmt.Errorf("predicate %s is not declared in schemas", fact.Predicate)
	}

	if len(fact.Args) != sym.Arity {
		return ast.Atom{}, fmt.Errorf("predicate %s expects %d args, got %d", fact.Predicate, sym.Arity, len(fact.Args))
	}

	// Fetch the declaration to get expected types
	var decl *ast.Decl
	if e.queryContext != nil {
		decl = e.queryContext.PredToDecl[sym]
	}

	args := make([]ast.BaseTerm, len(fact.Args))
	for i, raw := range fact.Args {
		var expectedType ast.ConstantType = -1 // -1 means unknown/any
		if decl != nil && len(decl.Bounds) > 0 {
			// Only the first bound declaration is consulted. A predicate
			// with multiple Decl overloads may mistype arguments that match
			// a later overload; such overloads are currently unsupported.
			bounds := decl.Bounds[0].Bounds
			if len(bounds) > i {
				if c, ok := bounds[i].(ast.Constant); ok {
					switch c.Symbol {
					case "/name":
						expectedType = ast.NameType
					case "/string":
						expectedType = ast.StringType
					case "/number":
						expectedType = ast.NumberType
					case "/float64":
						expectedType = ast.Float64Type
					case "/time":
						expectedType = ast.TimeType
					case "/duration":
						expectedType = ast.DurationType
					case "/bytes":
						expectedType = ast.BytesType
					}
				}
			}
		}

		term, err := convertValueToTypedTerm(raw, expectedType)
		if err != nil {
			return ast.Atom{}, fmt.Errorf("predicate %s arg %d: %w", fact.Predicate, i, err)
		}
		args[i] = term
	}

	return ast.Atom{Predicate: sym, Args: args}, nil
}

// convertValueToTypedTerm converts a value to a Mangle BaseTerm, enforcing expected type if known.
//
// Known limitation: only Go strings are coerced to the expected Name/String
// type. A non-string value (e.g. an int for a /name argument) falls through
// to generic encoding and is stored with its natural type, which may violate
// the Decl bound without error. Callers must pass correctly typed values;
// silently stored mistyped facts match nothing downstream.
func convertValueToTypedTerm(value any, expectedType ast.ConstantType) (ast.BaseTerm, error) {
	// Fail closed on nil: json.Marshal(nil) succeeds and yields "null", so
	// without this guard a missing argument would be asserted into the
	// kernel as the literal four-character string "null" — indistinguishable
	// downstream from a genuine "null" value. A nil fact argument has no
	// Mangle encoding, so refuse it with an honest error.
	if value == nil {
		return nil, fmt.Errorf("unsupported fact argument type <nil>: nil arguments have no Mangle encoding")
	}

	// 1. If we have a strict type expectation, try to coerce or validate
	switch expectedType {
	case ast.NameType:
		if s, ok := value.(string); ok {
			// Force conversion to Name constant (Atom)
			if !strings.HasPrefix(s, "/") {
				return ast.Name("/" + s)
			}
			return ast.Name(s)
		}
		// If it's already a NameType constant, let it fall through
	case ast.StringType:
		if s, ok := value.(string); ok {
			// Force conversion to String constant, IGNORING identifier heuristics
			return ast.String(s), nil
		}
	}

	// 2. Fall back to type matching
	// Note: Complex nested structs or map recursion currently handled by default JSON marshalling
	switch v := value.(type) {
	case ast.BaseTerm:
		return v, nil
	case types.MangleAtom:
		// The explicit atom type. It has no String method, so before this
		// case it fell through to the JSON default and was stored as the
		// string constant "\"/yes\"": every rule that matched the atom by
		// name saw nothing, silently, for every caller that used the type.
		name := string(v)
		if !strings.HasPrefix(name, "/") {
			name = "/" + name
		}
		return ast.Name(name)
	case types.MangleString:
		return ast.String(string(v)), nil
	case string:
		if strings.HasPrefix(v, "/") {
			// Explicit Name syntax in string ALWAYS wins
			name, err := ast.Name(v)
			if err != nil {
				return nil, err
			}
			return name, nil
		}

		// Heuristics (only used if type is NOT strictly StringType)
		if expectedType != ast.StringType {
			// Auto-Atomizer: Promote identifier-like strings to Atoms if we expect Name or it's unknown
			if isIdentifier(v) {
				name, err := ast.Name("/" + v)
				if err == nil {
					return name, nil
				}
			}
		}
		return ast.String(v), nil
	case fmt.Stringer:
		return ast.String(v.String()), nil
	case int:
		return ast.Number(int64(v)), nil
	case int32:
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
		constants := make([]ast.Constant, len(v))
		for i, item := range v {
			constants[i] = ast.String(item)
		}
		return ast.List(constants), nil
	case []any:
		constants := make([]ast.Constant, 0, len(v))
		for i, item := range v {
			s, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("unsupported list element type %T at index %d: only strings supported", item, i)
			}
			constants = append(constants, ast.String(s))
		}
		return ast.List(constants), nil
	case map[string]string:
		// Checked for the same reason as the default branch below, even
		// though a map of strings cannot actually fail to marshal: the point
		// is that no branch here may return a constant it did not encode.
		encoded, err := json.Marshal(v)
		if err != nil {
			return nil, fmt.Errorf("unsupported fact argument type %T: %w", v, err)
		}
		return ast.String(string(encoded)), nil
	case map[string]any:
		// This branch really can fail -- a NaN, an Inf, a func or a channel
		// nested anywhere in the map -- and dropping the error was the worst
		// version of that. A failed marshal yields nil, whose string form is
		// "", so the fact was asserted into the kernel as an EMPTY STRING in
		// place of its actual value. Nothing downstream can tell that apart
		// from a genuinely empty argument, so the kernel goes on to derive
		// with full confidence from a value that is not the value. Refusing
		// to build the constant is the only honest option.
		encoded, err := json.Marshal(v)
		if err != nil {
			return nil, fmt.Errorf("unsupported fact argument type %T: %w", v, err)
		}
		return ast.String(string(encoded)), nil
	default:
		encoded, err := json.Marshal(v)
		if err != nil {
			return nil, fmt.Errorf("unsupported fact argument type %T: %w", v, err)
		}
		return ast.String(string(encoded)), nil
	}
}

// Query evaluates a query expressed in Mangle notation. Rows come back in a
// stable order so callers that take the first row get the same answer every
// time.
func (e *Engine) Query(ctx context.Context, query string) (*QueryResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	logging.KernelDebug("Query: %s", query)
	shape, err := parseQueryShapeContext(ctx, query)
	if err != nil {
		logging.Get(logging.CategoryKernel).Error("Query parse failed: %s - %v", query, err)
		return nil, err
	}

	e.mu.RLock()
	queryContext := e.queryContext
	if queryContext == nil {
		e.mu.RUnlock()
		return nil, errNoSchemas
	}

	decl, ok := queryContext.PredToDecl[shape.atom.Predicate]
	if !ok {
		e.mu.RUnlock()
		return nil, fmt.Errorf("predicate %s is not declared", shape.atom.Predicate.Symbol)
	}
	if err := e.derivedReadErrorLocked(shape.atom.Predicate); err != nil {
		e.mu.RUnlock()
		return nil, err
	}
	// A completed fixpoint is authoritative. Only the deferred-query path
	// needs the top-down evaluator. It cannot apply a lattice's merge.
	deferred := e.dirtyAll || e.dirtyRemoval || len(e.dirtyPreds) > 0
	evalRules := (deferred || decl.DeferredPredicate()) && len(queryContext.PredToRules[shape.atom.Predicate]) > 0 && !isLattice(decl)
	// Many declarations omit a mode. Default to all outputs when evaluating
	// a deferred query against those predicates.
	var mode ast.Mode
	if evalRules {
		if modes := decl.Modes(); len(modes) > 0 {
			mode = modes[0]
		} else {
			mode = make(ast.Mode, len(shape.atom.Args))
			for i := range mode {
				mode[i] = ast.ArgModeOutput
			}
		}
	}
	// The read lock stays held by the evaluation below, which releases it:
	// a writer must not change the store under a running scan. A canceled
	// query returns at once; its scans stop at the next row (they observe ctx).

	// Use a reasonable default timeout if not provided
	var timeoutDuration time.Duration
	if e.config.QueryTimeout > 0 {
		timeoutDuration = time.Duration(e.config.QueryTimeout) * time.Second
	} else {
		timeoutDuration = 5 * time.Second
	}

	// If context doesn't have a deadline, apply our default
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeoutDuration)
		defer cancel()
	}
	// EvalQuery uses this same store for every nested premise. Keep the
	// captured program and store snapshot, but make each store scan observe the
	// caller's cancellation as it visits rows.
	querySnapshot := *queryContext
	querySnapshot.Store = contextBoundFactStore{ctx: ctx, store: queryContext.Store}
	queryContext = &querySnapshot

	start := time.Now()
	resultChan := make(chan []map[string]any, 1)
	errChan := make(chan error, 1)

	go func() {
		defer e.mu.RUnlock()
		type queryRow struct {
			bindings map[string]any
			sortKey  string
		}
		var rows []queryRow
		var seen factstore.SimpleInMemoryStore
		if evalRules {
			seen = factstore.NewSimpleInMemoryStore()
		}
		varNames := make([]string, 0, len(shape.variables))
		seenVar := make(map[string]bool, len(shape.variables))
		for _, binding := range shape.variables {
			if !seenVar[binding.Name] {
				seenVar[binding.Name] = true
				varNames = append(varNames, binding.Name)
			}
		}
		keyParts := make([]string, len(varNames))
		emit := func(fact ast.Atom) error {
			select {
			case <-ctx.Done():
				return ctx.Err()
			default:
			}

			row := make(map[string]any, len(shape.variables))
			for _, binding := range shape.variables {
				if binding.Index >= len(fact.Args) {
					continue
				}
				row[binding.Name] = convertBaseTermToInterface(fact.Args[binding.Index])
			}
			for i, name := range varNames {
				keyParts[i] = fmt.Sprint(row[name])
			}
			rows = append(rows, queryRow{bindings: row, sortKey: strings.Join(keyParts, "\x00")})
			return nil
		}
		accept := func(fact ast.Atom) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			// Constants in the query filter the rows. EvalQuery only
			// binds args whose mode is input, and the modes in play
			// here are all output, so without this an unfiltered
			// derivation would ignore query constants entirely.
			if !factstore.Matches(shape.atom.Args, fact.Args) {
				return nil
			}
			if !repeatedVariablesAgree(shape.atom.Args, fact.Args) {
				return nil
			}
			if evalRules && !seen.Add(fact) {
				return nil
			}
			return emit(fact)
		}
		// Stored facts first. EvalQuery only iterates PredToRules, so
		// a predicate with no rules (EDB) never yields rows from
		// evaluation alone.
		if err := queryContext.Store.GetFacts(queryStorePattern(shape.atom), accept); err != nil {
			errChan <- err
			return
		}
		// Deferred rule derivations may add rows missing from the store.
		if evalRules {
			if err := queryContext.EvalQuery(shape.atom, mode, unionfind.New(), func(fact ast.Atom) error {
				if !fact.IsGround() {
					return ctx.Err()
				}
				return accept(fact)
			}); err != nil {
				errChan <- err
				return
			}
		}
		// Sort once after both sources are collected so store and
		// derived rows interleave by value rather than by source.
		sort.SliceStable(rows, func(i, j int) bool {
			return rows[i].sortKey < rows[j].sortKey
		})
		var results []map[string]any
		if len(rows) > 0 {
			results = make([]map[string]any, len(rows))
			for i, row := range rows {
				results[i] = row.bindings
			}
		}
		resultChan <- results
	}()

	select {
	case results := <-resultChan:
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		logging.KernelDebug("Query completed: %s -> %d results in %s", query, len(results), time.Since(start))
		return &QueryResult{
			Bindings: results,
			Duration: time.Since(start),
		}, nil
	case err := <-errChan:
		logging.Get(logging.CategoryKernel).Error("Query execution failed: %s - %v", query, err)
		return nil, err
	case <-ctx.Done():
		logging.Get(logging.CategoryKernel).Warn("Query canceled: %s after %v (%v)", query, time.Since(start), ctx.Err())
		return nil, ctx.Err()
	}
}

// GetFacts retrieves all facts for a given predicate.
func (e *Engine) GetFacts(predicate string) ([]Fact, error) {
	// The scan holds the read lock: Clear and Reset swap e.store and every
	// writer changes it under the write lock.
	e.mu.RLock()
	defer e.mu.RUnlock()
	sym, ok := e.predicateIndex[predicate]
	if !ok {
		return nil, fmt.Errorf("predicate %s is not declared", predicate)
	}
	if err := e.derivedReadErrorLocked(sym); err != nil {
		return nil, err
	}

	var results []Fact
	err := e.store.GetFacts(ast.NewQuery(sym), func(atom ast.Atom) error {
		args := make([]any, len(atom.Args))
		for i, arg := range atom.Args {
			args[i] = convertBaseTermToInterface(arg)
		}
		results = append(results, Fact{
			Predicate: predicate,
			Args:      args,
			Line:      0,
		})
		return nil
	})

	return results, err
}

// AtomStrings returns every fact the store holds for predicate, each rendered
// by the engine itself (ast.Atom.String) and sorted. GetFacts projects
// names, strings, bytes, and composite values as Go strings. Use AtomStrings
// when a caller needs the original literal types in a whole fact.
func (e *Engine) AtomStrings(predicate string) ([]string, error) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	sym, ok := e.predicateIndex[predicate]
	if !ok {
		return nil, fmt.Errorf("predicate %s is not declared", predicate)
	}
	if err := e.derivedReadErrorLocked(sym); err != nil {
		return nil, err
	}

	var atoms []string
	err := e.store.GetFacts(ast.NewQuery(sym), func(atom ast.Atom) error {
		atoms = append(atoms, atom.String())
		return nil
	})
	sort.Strings(atoms)
	return atoms, err
}

// GetStats returns overall statistics for the fact store.
func (e *Engine) GetStats() Stats {
	e.mu.RLock()
	defer e.mu.RUnlock()

	counts := make(map[string]int)
	for _, sym := range e.store.ListPredicates() {
		pred := sym.Symbol
		localCount := 0
		_ = e.store.GetFacts(ast.NewQuery(sym), func(ast.Atom) error {
			localCount++
			return nil
		})
		counts[pred] = localCount
	}

	return Stats{
		TotalFacts:      e.store.EstimateFactCount(),
		PredicateCounts: counts,
		LastUpdate:      e.lastUpdate,
	}
}

// Clear removes all facts from the store, keeping schemas and rules loaded.
func (e *Engine) Clear() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.proofRevision++
	e.store = newBaseStore()
	e.factCount = 0
	e.fileFacts = make(map[string][]ast.Atom)
	e.idbBase = nil
	// Clearing leaves an unevaluated store. Program facts and rules with no
	// base prerequisites may still answer a deferred query.
	e.dirtyAll, e.dirtyRemoval, e.dirtyPreds = e.programInfo != nil, false, nil
	e.derivedReadErr = nil
	e.lastUpdate = time.Now()

	// The query evaluator holds its own copy of the store reference
	// (rebuildProgramLocked sets QueryContext.Store, and Store is a value field
	// on QueryContext). Swapping e.store above therefore leaves queryContext
	// bound to the discarded store: Query would keep answering from pre-Clear
	// facts while GetFacts/AddFacts/GetStats used the new one, and the two read
	// paths would disagree permanently.
	//
	// Reset() avoids this by nilling queryContext, but Clear() deliberately
	// keeps the schema loaded and Query returns errNoSchemas on a nil context
	// (see Query), so nilling is not an option here. Rebind by publishing a NEW
	// QueryContext rather than mutating the existing one: Query copies the
	// pointer under RLock and then evaluates outside it, so an in-flight query
	// must keep reading a consistent object.
	if e.queryContext != nil {
		e.queryContext = &mengine.QueryContext{
			PredToRules: e.queryContext.PredToRules,
			PredToDecl:  e.queryContext.PredToDecl,
			Store:       e.store,
		}
	}
}

// Reset clears all facts AND schema definitions, restoring the engine to a blank slate.
func (e *Engine) Reset() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.proofRevision++
	e.store = newBaseStore()
	e.factCount = 0
	e.fileFacts = make(map[string][]ast.Atom)
	e.programInfo = nil
	e.strata = nil
	e.predToStratum = nil
	e.queryContext = nil
	e.predicateIndex = make(map[string]ast.PredicateSym)
	e.schemaFragments = nil
	e.derivedCount = 0
	e.rules = ruleGraph{}
	e.idbBase = nil
	e.dirtyAll, e.dirtyRemoval, e.dirtyPreds = false, false, nil
	e.derivedReadErr = nil
	e.lastUpdate = time.Now()
}

// Close cleans up engine resources.
func (e *Engine) Close() error {
	return nil
}

// GetProgramInfo returns the current ProgramInfo, or nil if schemas haven't been loaded.
// Callers must NOT mutate the returned pointer.
func (e *Engine) GetProgramInfo() *analysis.ProgramInfo {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.programInfo
}

type queryVariable struct {
	Name  string
	Index int
}

type queryShape struct {
	atom      ast.Atom
	variables []queryVariable
}

// Narrow the scan by its first constant. Apply the other filters in the
// context-aware callback so a scan can stop even when no row passes them.
func queryStorePattern(atom ast.Atom) ast.Atom {
	bound := -1
	for i, arg := range atom.Args {
		switch arg.(type) {
		case ast.Constant:
			if bound >= 0 {
				pattern := ast.NewQuery(atom.Predicate)
				pattern.Args[bound] = atom.Args[bound]
				return pattern
			}
			bound = i
		case ast.Variable:
		default:
			return ast.NewQuery(atom.Predicate)
		}
	}
	return atom
}

func parseQueryShapeContext(ctx context.Context, query string) (*queryShape, error) {
	clean := strings.TrimSpace(query)
	if clean == "" {
		return nil, fmt.Errorf("empty query")
	}

	if strings.HasPrefix(clean, "?") {
		clean = strings.TrimSpace(clean[1:])
	}
	if strings.HasSuffix(clean, ".") {
		clean = strings.TrimSpace(clean[:len(clean)-1])
	}

	atom, err := ParseAtomContext(ctx, clean)
	if err != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		// Attempt again with a trailing period
		atom, err = ParseAtomContext(ctx, clean+".")
		if err != nil {
			return nil, fmt.Errorf("failed to parse query %q: %w", query, err)
		}
	}

	variables := make([]queryVariable, 0, len(atom.Args))
	for idx, arg := range atom.Args {
		if variable, ok := arg.(ast.Variable); ok {
			variables = append(variables, queryVariable{
				Name:  variable.Symbol,
				Index: idx,
			})
		}
	}

	return &queryShape{
		atom:      atom,
		variables: variables,
	}, nil
}

// contextBoundFactStore makes Query cancellation visible to every upstream
// Mangle scan. EvalQuery resolves nested premises through ReadOnlyFactStore;
// wrapping only the outer Query callback would leave those scans running after
// the caller has stopped waiting.
// isLattice reports whether a Decl hosts a merge lattice: one functional
// dependency and a merge predicate, the shape the engine replaces rows for.
func isLattice(decl *ast.Decl) bool {
	if decl == nil || len(decl.FunDeps()) != 1 {
		return false
	}
	_, merge := decl.MergePredicate()
	return merge.Symbol != ""
}

type contextBoundFactStore struct {
	ctx   context.Context
	store factstore.ReadOnlyFactStore
}

func (s contextBoundFactStore) GetFacts(query ast.Atom, yield func(ast.Atom) error) error {
	if err := s.ctx.Err(); err != nil {
		return err
	}
	return s.store.GetFacts(query, func(fact ast.Atom) error {
		if err := s.ctx.Err(); err != nil {
			return err
		}
		return yield(fact)
	})
}

func (s contextBoundFactStore) Contains(query ast.Atom) bool {
	return s.ctx.Err() == nil && s.store.Contains(query)
}

func (s contextBoundFactStore) ListPredicates() []ast.PredicateSym {
	return s.store.ListPredicates()
}

func (s contextBoundFactStore) EstimateFactCount() int {
	return s.store.EstimateFactCount()
}

// repeatedVariablesAgree enforces that a variable appearing more than once
// in the query binds equal values, so pair(X, X) keeps only diagonal rows.
// The wildcard "_" is exempt: each occurrence binds independently.
func repeatedVariablesAgree(queryArgs, factArgs []ast.BaseTerm) bool {
	if len(queryArgs) != len(factArgs) {
		return false
	}
	seen := make(map[string]ast.BaseTerm, len(queryArgs))
	for i, qarg := range queryArgs {
		variable, ok := qarg.(ast.Variable)
		if !ok || variable.Symbol == "_" {
			continue
		}
		key := factArgs[i]
		if prev, dup := seen[variable.Symbol]; dup {
			if !prev.Equals(key) {
				return false
			}
			continue
		}
		seen[variable.Symbol] = key
	}
	return true
}

// isIdentifier checks if a string is a valid Mangle identifier.
func isIdentifier(s string) bool {
	if s == "" {
		return false
	}
	// Simple check: starts with lowercase, alphanumeric + underscore
	// Mangle identifier: [a-z][a-zA-Z0-9_]*
	c := s[0]
	if !((c >= 'a' && c <= 'z') || c == '_') {
		return false
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_') {
			return false
		}
	}
	return true
}

func convertBaseTermToInterface(term ast.BaseTerm) any {
	switch v := term.(type) {
	case ast.Constant:
		return constantToInterface(v)
	case ast.Variable:
		return v.Symbol
	case ast.ApplyFn:
		return v.String()
	default:
		return fmt.Sprintf("%v", term)
	}
}

func constantToInterface(constant ast.Constant) any {
	switch constant.Type {
	case ast.StringType:
		return constant.Symbol
	case ast.NameType:
		return constant.Symbol
	case ast.BytesType:
		return constant.Symbol
	case ast.NumberType:
		return constant.NumValue
	case ast.Float64Type:
		return math.Float64frombits(uint64(constant.NumValue))
	case ast.TimeType:
		return time.Unix(0, constant.NumValue).UTC()
	case ast.DurationType:
		return time.Duration(constant.NumValue)
	case ast.ListShape, ast.MapShape, ast.PairShape, ast.StructShape:
		// Composite constants keep their payload in child terms. Render it
		// with the engine's Mangle spelling, including nested literal types.
		return constant.String()
	default:
		// DEFENSIVE: Fallback to Symbol instead of String() to avoid quotes/formatting
		// Log warning for unknown types to catch new AST types early
		logging.Get(logging.CategoryKernel).Warn("constantToInterface: unknown constant type %v, using Symbol fallback", constant.Type)
		return constant.Symbol
	}
}

func (e *Engine) removeFactsLocked(file string) int {
	if file == "" {
		return 0
	}

	target := canonicalPath(file)
	removed := 0

	// Fast path: use reverse index
	if atoms, ok := e.fileFacts[target]; ok {
		for _, atom := range atoms {
			if e.store.Remove(atom) {
				if e.factCount > 0 {
					e.factCount--
				}
				e.forgetBaseLocked(atom)
				e.markDirtyLocked(true, atom.Predicate.Symbol)
				removed++
			}
		}
		delete(e.fileFacts, target)
	}
	if removed > 0 {
		e.lastUpdate = time.Now()
	}

	// Optimization: Fallback path removed.
	// The fileFacts index is guaranteed to be consistent for all explicitly added facts
	// via insertFactLocked. What was derived from the removed facts is not
	// removed here: the removal is recorded, and the next evaluation clears the
	// derived facts downstream of it before re-deriving (rederiveLocked).
	// This avoids an O(N) scan of the entire fact store.

	return removed
}

func canonicalPath(path string) string {
	if path == "" {
		return ""
	}
	clean := filepath.Clean(path)
	return strings.ReplaceAll(clean, "\\", "/")
}

// PushFact is a convenience method for adding a single fact by predicate and args.
// This method name matches the interface expected by browser automation.
func (e *Engine) PushFact(predicate string, args ...any) error {
	return e.AddFact(predicate, args...)
}

// QueryFacts returns facts matching a predicate pattern (for compatibility with browser).
// An undeclared predicate yields nil — indistinguishable from "no facts" by
// design, since callers range over the result. The miss is debug-logged so a
// typo'd predicate name still leaves a trace.
func (e *Engine) QueryFacts(predicate string, args ...string) []Fact {
	facts, err := e.GetFacts(predicate)
	if err != nil {
		logging.KernelDebug("QueryFacts: %v", err)
		return nil
	}

	// Filter by args if provided
	if len(args) == 0 {
		sort.Slice(facts, func(i, j int) bool { return facts[i].String() < facts[j].String() })
		return facts
	}

	var filtered []Fact
	for _, f := range facts {
		match := true
		for i, arg := range args {
			if i < len(f.Args) && arg != "" {
				stored := types.ExtractString(f.Args[i])
				// Handle Mangle named constants (prefixed with /)
				// Compare both the raw value and stripped version
				if stored != arg && stored != "/"+arg && strings.TrimPrefix(stored, "/") != arg {
					match = false
					break
				}
			}
		}
		if match {
			filtered = append(filtered, f)
		}
	}
	sort.Slice(filtered, func(i, j int) bool { return filtered[i].String() < filtered[j].String() })
	return filtered
}

// GetFactsSeq retrieves all facts for a given predicate as an iterator.
func (e *Engine) GetFactsSeq(predicate string) iter.Seq[Fact] {
	return func(yield func(Fact) bool) {
		// Collected under the read lock and yielded after it: the caller's
		// loop body may write to the engine, which needs the write lock.
		facts, err := e.GetFacts(predicate)
		if err != nil {
			return
		}
		for _, fact := range facts {
			if !yield(fact) {
				return
			}
		}
	}
}

// EvaluateRule evaluates a specific rule and returns matching facts as an iterator.
func (e *Engine) EvaluateRule(predicate string) iter.Seq[Fact] {
	return e.GetFactsSeq(predicate)
}
