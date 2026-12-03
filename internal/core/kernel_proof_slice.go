package core

import (
	"fmt"
	"sort"
	"time"

	"codenerd/internal/logging"

	"codeberg.org/TauCeti/mangle-go/analysis"
	"codeberg.org/TauCeti/mangle-go/ast"
	"codeberg.org/TauCeti/mangle-go/engine"
	"codeberg.org/TauCeti/mangle-go/factstore"
	"codeberg.org/TauCeti/mangle-go/provenance"
)

// =============================================================================
// PROOF SLICES: RECORDING ON DEMAND, FOR ONE GOAL
// =============================================================================
//
// A derivation recorder installed on evaluate() records every solution of
// every rule in every semi-naive round. On a kernel that holds the world model
// that is a full fixpoint per write (the incremental paths cannot feed a
// recorder) and close to a gigabyte of events, and it was paid on every write
// while recording was on, whether or not anyone asked "why". Measured
// 2026-11-12 on codeNERD's own world model (575k EDB facts): a per-turn write
// took 3 ms with recording off and 8 s with it on, and the heap grew by about
// 900 MiB; a live deliberation spent minutes of kernel lock time this way.
//
// A proof of a goal only needs the derivations of the predicates the goal
// depends on. So evaluation never records, and Explain records what it
// needs when it is asked: the slice of the program upstream of the goal's
// predicate (every rule whose head the goal reaches through rule bodies,
// negation, aggregation, deferred premises and lattice merges), evaluated
// with a recorder over the EDB rows of exactly those predicates.
//
// The slice's model equals the kernel's on every slice predicate. A stratified
// program's model restricted to a set of predicates closed under dependency
// is determined by the rules and EDB of that set alone, and semi-naive
// evaluation of a predicate reads only its dependencies, so the slice's
// rounds produce the same solutions, and the recorder the same events, for
// those predicates as a recorded full pass would.
// TestProofSlice_MatchesTheFullRecordedPass checks the proofs against a
// recorded full evaluation of the whole program.
//
// A slice is a recording of one evaluation: it is keyed by the kernel's write
// generation and program, and is dropped on evaluation. Pending writes cannot
// be replayed while queries still read the previous evaluated store.

// proofSliceCacheMax bounds the goals one evaluation keeps recordings for.
const proofSliceCacheMax = 16

// proofSlice is one goal predicate's recorded slice of one evaluation.
type proofSlice struct {
	recorder *provenance.MemoryRecorder
	store    factstore.FactStoreWithRemove
	rules    int
	edbRows  int
	elapsed  time.Duration
}

// proofSliceCache holds the slices recorded for the current evaluation.
type proofSliceCache struct {
	generation uint64
	program    *analysis.ProgramInfo
	byPred     map[ast.PredicateSym]*proofSlice
}

// proofSliceLocked returns the recorded slice for goal's predicate, recording
// it if this evaluation has none yet. A one-off caller can bypass the cache.
// The kernel must be evaluated and the caller holds k.mu exclusively.
func (k *RealKernel) proofSliceLocked(goal ast.Atom, cache bool) (*proofSlice, error) {
	if !k.proofReplayReadyLocked() {
		return nil, ErrProofPendingEvaluation
	}
	if k.programInfo == nil || k.cone == nil {
		return nil, fmt.Errorf("Explain: kernel program not built")
	}
	if !k.store.Contains(goal) {
		return nil, provenance.ErrNoProof
	}
	pred := goal.Predicate
	if !cache {
		return k.recordProofSliceLocked(pred)
	}
	gen := k.generation.Load()
	if k.proofs.generation != gen || k.proofs.program != k.programInfo || k.proofs.byPred == nil {
		k.proofs = proofSliceCache{generation: gen, program: k.programInfo, byPred: make(map[ast.PredicateSym]*proofSlice)}
	}
	if s, ok := k.proofs.byPred[pred]; ok {
		return s, nil
	}
	s, err := k.recordProofSliceLocked(pred)
	if err != nil {
		return nil, err
	}
	if len(k.proofs.byPred) >= proofSliceCacheMax {
		k.proofs.byPred = make(map[ast.PredicateSym]*proofSlice)
	}
	k.proofs.byPred[pred] = s
	return s, nil
}

// proofReplayReadyLocked reports whether asserted and evaluated rows agree.
func (k *RealKernel) proofReplayReadyLocked() bool {
	return !k.factsDirty.Load() && !k.policyDirty && !k.dirtyAll && len(k.dirtyPreds) == 0
}

// recordProofSliceLocked evaluates the slice of the program upstream of pred
// with a derivation recorder, over a fresh store holding only that slice's
// EDB rows and program facts.
func (k *RealKernel) recordProofSliceLocked(pred ast.PredicateSym) (*proofSlice, error) {
	started := time.Now()
	up := map[ast.PredicateSym]struct{}{pred: {}}
	queue := []ast.PredicateSym{pred}
	add := func(dep ast.PredicateSym) {
		if _, seen := up[dep]; !seen {
			up[dep] = struct{}{}
			queue = append(queue, dep)
		}
	}
	ruleIdx := make([]int, 0, 64)
	strataByIndex := make(map[int]analysis.Nodeset)
	names := make(map[string]struct{})
	for i := 0; i < len(queue); i++ {
		sym := queue[i]
		names[sym.Symbol] = struct{}{}
		if decl := k.programInfo.Decls[sym]; decl != nil {
			// A live provider could return different witnesses than it did
			// during the evaluated fixpoint, even if the output is identical.
			if decl.IsExternal() {
				return nil, fmt.Errorf("proof unavailable for %s: external input %s was not recorded", pred, sym)
			}
			if len(decl.FunDeps()) == 1 {
				if _, merge := decl.MergePredicate(); merge.Symbol != "" {
					add(merge)
				}
			}
		}
		if stratum, ok := k.predToStratum[sym]; ok {
			if strataByIndex[stratum] == nil {
				strataByIndex[stratum] = make(analysis.Nodeset)
			}
			strataByIndex[stratum][sym] = struct{}{}
		}
		for _, idx := range k.cone.rulesByHead[sym.Symbol] {
			rule := k.cone.rules[idx]
			if rule.Head.Predicate != sym {
				continue
			}
			ruleIdx = append(ruleIdx, idx)
			for _, p := range rule.Premises {
				if dep, ok := premisePredicate(p); ok {
					add(dep)
				}
			}
		}
	}
	sort.Ints(ruleIdx)
	rules := make([]ast.Clause, len(ruleIdx))
	for i, idx := range ruleIdx {
		rules[i] = k.cone.rules[idx]
	}
	order := make([]int, 0, len(strataByIndex))
	for s := range strataByIndex {
		order = append(order, s)
	}
	sort.Ints(order)
	// A stratum is a layer of independent components; the slice keeps its own
	// members of each, and a component's members are all upstream or none is.
	strata := make([]analysis.Nodeset, len(order))
	predToStratum := make(map[ast.PredicateSym]int)
	for i, s := range order {
		strata[i] = strataByIndex[s]
		for sym := range strata[i] {
			predToStratum[sym] = i
		}
	}

	var initial []ast.Atom
	var initialTimes []*ast.Interval
	for i, fact := range k.programInfo.InitialFacts {
		if _, ok := up[fact.Predicate]; !ok {
			continue
		}
		initial = append(initial, fact)
		if i < len(k.programInfo.InitialFactTimes) {
			initialTimes = append(initialTimes, k.programInfo.InitialFactTimes[i])
		}
	}
	if len(initialTimes) != len(initial) {
		initialTimes = nil
	}
	sub := &analysis.ProgramInfo{
		EdbPredicates:    k.programInfo.EdbPredicates,
		IdbPredicates:    k.programInfo.IdbPredicates,
		InitialFacts:     initial,
		InitialFactTimes: initialTimes,
		Rules:            rules,
		Decls:            k.programInfo.Decls,
	}

	atoms, err := k.edbAtomsOfLocked(names)
	if err != nil {
		return nil, err
	}
	selected := atoms[:0]
	for _, atom := range atoms {
		if _, ok := up[atom.Predicate]; ok {
			selected = append(selected, atom)
		}
	}
	store := newEvaluationFactStore(len(selected))
	for _, atom := range selected {
		store.Add(atom)
	}
	recorder := provenance.NewMemoryRecorder()
	opts := append([]engine.EvalOption{
		engine.WithCreatedFactLimit(k.effectiveDerivedFactLimitLocked()),
		engine.WithDerivationRecorder(recorder),
	}, k.externalPredicateOptionsLocked()...)
	if _, err := engine.EvalStratifiedProgramWithStats(sub, strata, predToStratum, store, opts...); err != nil {
		return nil, fmt.Errorf("Explain: recording the proof slice of %s: %w", pred, err)
	}
	s := &proofSlice{recorder: recorder, store: store, rules: len(rules), edbRows: len(selected), elapsed: time.Since(started)}
	logging.KernelDebug("Explain: recorded the proof slice of %s: %d predicates, %d rules, %d EDB rows, %d events in %v",
		pred, len(up), s.rules, s.edbRows, len(recorder.Events()), s.elapsed)
	return s, nil
}

// edbAtomsOfLocked is every EDB row of the named predicates as its store atom.
func (k *RealKernel) edbAtomsOfLocked(preds map[string]struct{}) ([]ast.Atom, error) {
	var atoms []ast.Atom
	if k.factIndex != nil {
		names := make([]string, 0, len(preds))
		for p := range preds {
			names = append(names, p)
		}
		sort.Strings(names)
		for _, p := range names {
			held, err := k.heldAtomsLocked(p)
			if err != nil {
				return nil, err
			}
			atoms = append(atoms, held...)
		}
		return atoms, nil
	}
	for f := range k.facts.all() {
		if _, ok := preds[f.Predicate]; !ok {
			continue
		}
		atom, err := k.factToAtomLocked(f)
		if err != nil {
			return nil, err
		}
		atoms = append(atoms, atom)
	}
	return atoms, nil
}
