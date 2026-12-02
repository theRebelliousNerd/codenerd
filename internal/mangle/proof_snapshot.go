package mangle

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"codeberg.org/TauCeti/mangle-go/analysis"
	"codeberg.org/TauCeti/mangle-go/ast"
	mengine "codeberg.org/TauCeti/mangle-go/engine"
	"codeberg.org/TauCeti/mangle-go/factstore"
	"codeberg.org/TauCeti/mangle-go/provenance"
	"codeberg.org/TauCeti/mangle-go/unionfind"
)

type proofSnapshot struct {
	revision      uint64
	limit         int
	info          analysis.ProgramInfo
	strata        []analysis.Nodeset
	predToStratum map[ast.PredicateSym]int
	store         factstore.FactStoreWithRemove
	base          factstore.SimpleInMemoryStore
	materialized  bool
	goals         []ast.Atom
}

func (e *Engine) proofSnapshot(ctx context.Context, pattern ast.Atom) (*proofSnapshot, error) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	if e.programInfo == nil {
		return nil, errNoSchemas
	}
	decl := e.programInfo.Decls[pattern.Predicate]
	if decl == nil {
		return nil, fmt.Errorf("predicate %s is not declared", pattern.Predicate.Symbol)
	}
	if err := e.derivedReadErrorLocked(pattern.Predicate); err != nil {
		return nil, err
	}
	s := &proofSnapshot{
		revision:      e.proofRevision,
		limit:         e.config.DerivedFactsLimit,
		info:          *e.programInfo,
		base:          factstore.NewSimpleInMemoryStore(),
		store:         newBaseStore(),
		predToStratum: make(map[ast.PredicateSym]int),
		materialized:  !e.dirtyAll && !e.dirtyRemoval && len(e.dirtyPreds) == 0 && !decl.DeferredPredicate(),
	}
	if s.materialized {
		if err := s.collectGoals(ctx, e.store, pattern); err != nil {
			return nil, err
		}
		if len(s.goals) == 0 {
			return s, nil
		}
	}

	// Include every directly or transitively read predicate, including the
	// comparator named only in a merge declaration.
	needed := map[ast.PredicateSym]bool{pattern.Predicate: true}
	queue := []ast.PredicateSym{pattern.Predicate}
	add := func(sym ast.PredicateSym) {
		if !needed[sym] {
			needed[sym] = true
			queue = append(queue, sym)
		}
	}
	for i := 0; i < len(queue); i++ {
		sym := queue[i]
		if decl := s.info.Decls[sym]; isLattice(decl) {
			_, merge := decl.MergePredicate()
			add(merge)
		}
		for _, rule := range e.queryContext.PredToRules[sym] {
			for _, p := range rule.Premises {
				if dep, ok := premiseSymbol(p); ok {
					add(dep)
				}
			}
		}
		if err := e.store.GetFacts(ast.NewQuery(sym), func(atom ast.Atom) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if _, idb := e.programInfo.IdbPredicates[sym]; idb {
				if base, ok := e.idbBase[sym]; !ok || !base.Contains(atom) {
					return nil
				}
				s.base.Add(atom)
			}
			s.store.Add(atom)
			return nil
		}); err != nil {
			return nil, err
		}
	}
	s.info.Rules, s.info.InitialFacts, s.info.InitialFactTimes = nil, nil, nil
	for _, rule := range e.programInfo.Rules {
		if needed[rule.Head.Predicate] {
			s.info.Rules = append(s.info.Rules, bindProofWildcards(rule, s.info.Decls))
		}
	}
	for i, atom := range e.programInfo.InitialFacts {
		if needed[atom.Predicate] {
			s.info.InitialFacts = append(s.info.InitialFacts, atom)
			var interval *ast.Interval
			if i < len(e.programInfo.InitialFactTimes) {
				interval = e.programInfo.InitialFactTimes[i]
			}
			s.info.InitialFactTimes = append(s.info.InitialFactTimes, interval)
			s.base.Add(atom)
		}
	}
	for _, stratum := range e.strata {
		members := make(analysis.Nodeset)
		for sym := range stratum {
			if needed[sym] {
				members[sym] = struct{}{}
				s.predToStratum[sym] = len(s.strata)
			}
		}
		if len(members) > 0 {
			s.strata = append(s.strata, members)
		}
	}
	return s, ctx.Err()
}

// A positive relational wildcard is existential. Name it in the replay so
// the recorder retains the ground witness in its rule substitution. Leave
// transform rows and negated or top-down premises alone.
func bindProofWildcards(rule ast.Clause, decls map[ast.PredicateSym]*ast.Decl) ast.Clause {
	if rule.Transform != nil {
		return rule
	}
	vars := make(map[ast.Variable]bool)
	ast.AddVarsFromClause(rule, vars)
	if !vars[ast.Variable{Symbol: "_"}] {
		return rule
	}
	rule.Premises = append([]ast.Term(nil), rule.Premises...)
	for i, p := range rule.Premises {
		if atom, ok := p.(ast.Atom); ok {
			if decl := decls[atom.Predicate]; decl != nil && !decl.DeferredPredicate() && !decl.IsExternal() {
				rule.Premises[i] = ast.ReplaceWildcards(vars, atom)
			}
		}
	}
	return rule
}

func (s *proofSnapshot) collectGoals(ctx context.Context, store factstore.ReadOnlyFactStore, pattern ast.Atom) error {
	store = contextBoundFactStore{ctx: ctx, store: store}
	return store.GetFacts(queryStorePattern(pattern), func(atom ast.Atom) error {
		if factstore.Matches(pattern.Args, atom.Args) && repeatedVariablesAgree(pattern.Args, atom.Args) {
			s.goals = append(s.goals, atom)
		}
		return nil
	})
}

func (s *proofSnapshot) isBase(atom ast.Atom) bool {
	if _, idb := s.info.IdbPredicates[atom.Predicate]; !idb {
		return s.store.Contains(atom)
	}
	return s.base.Contains(atom)
}

func (s *proofSnapshot) trace(ctx context.Context, pattern ast.Atom, trace *DerivationTrace) error {
	if s.materialized && len(s.goals) == 0 {
		return nil
	}
	rec := provenance.NewMemoryRecorder()
	if _, err := mengine.EvalStratifiedProgramWithStats(&s.info, s.strata, s.predToStratum,
		proofContextStore{s.store, ctx}, mengine.WithCreatedFactLimit(s.limit), mengine.WithDerivationRecorder(rec)); err != nil {
		return fmt.Errorf("record proof for %s: %w", pattern.Predicate.Symbol, err)
	}
	if !s.materialized {
		if err := s.collectGoals(ctx, s.store, pattern); err != nil {
			return err
		}
		if decl := s.info.Decls[pattern.Predicate]; decl.DeferredPredicate() {
			if err := s.collectDeferredGoals(ctx, pattern, decl); err != nil {
				return err
			}
		}
	}
	sort.Slice(s.goals, func(i, j int) bool { return s.goals[i].String() < s.goals[j].String() })
	for _, goal := range s.goals {
		if err := ctx.Err(); err != nil {
			return err
		}
		var proof *provenance.ProofNode
		if s.isBase(goal) {
			proof = &provenance.ProofNode{Fact: goal, Kind: provenance.KindEDB}
		} else if s.store.Contains(goal) {
			recorded, err := BuildRecordedTraceProof(rec, s.store, goal, provenance.Options{MaxDepth: maxProofDepth - 1, MaxProofs: 1})
			if err != nil && !errors.Is(err, provenance.ErrNoProof) {
				return err
			}
			proof = recorded
		}
		if proof == nil {
			proof = &provenance.ProofNode{Fact: goal, Partial: true}
		}
		AppendRecordedProof(trace, proof, s.isBase)
	}
	return ctx.Err()
}

func (s *proofSnapshot) collectDeferredGoals(ctx context.Context, pattern ast.Atom, decl *ast.Decl) error {
	modes := decl.Modes()
	if len(modes) == 0 {
		return fmt.Errorf("deferred predicate %s has no query mode", pattern.Predicate.Symbol)
	}
	for i, mode := range modes[0] {
		if _, ground := pattern.Args[i].(ast.Constant); mode == ast.ArgModeInput && !ground {
			return fmt.Errorf("deferred predicate %s requires a constant at argument %d", pattern.Predicate.Symbol, i+1)
		}
	}
	qc := mengine.QueryContext{
		PredToRules: make(map[ast.PredicateSym][]ast.Clause),
		PredToDecl:  s.info.Decls,
		Store:       contextBoundFactStore{ctx: ctx, store: s.store},
	}
	for _, rule := range s.info.Rules {
		qc.PredToRules[rule.Head.Predicate] = append(qc.PredToRules[rule.Head.Predicate], rule)
	}
	seen := factstore.NewSimpleInMemoryStore()
	for _, atom := range s.goals {
		seen.Add(atom)
	}
	return qc.EvalQuery(pattern, modes[0], unionfind.New(), func(atom ast.Atom) error {
		if !atom.IsGround() {
			return ctx.Err()
		}
		if factstore.Matches(pattern.Args, atom.Args) && repeatedVariablesAgree(pattern.Args, atom.Args) && seen.Add(atom) {
			s.goals = append(s.goals, atom)
		}
		return ctx.Err()
	})
}

// proofContextStore allows cancellation to stop the recorder's store scans,
// while still exposing Remove for fixpoint operations such as lattice merge.
type proofContextStore struct {
	factstore.FactStoreWithRemove
	ctx context.Context
}

func (s proofContextStore) GetFacts(pattern ast.Atom, cb func(ast.Atom) error) error {
	return contextBoundFactStore{ctx: s.ctx, store: s.FactStoreWithRemove}.GetFacts(pattern, cb)
}
