package core

import (
	"context"
	"fmt"
	"time"

	"codeberg.org/TauCeti/mangle-go/ast"
	"codeberg.org/TauCeti/mangle-go/provenance"

	"codenerd/internal/mangle"
)

const maxTraceDepth = 10

// TraceQuery records the proof slice for the exact typed results of a query.
// Store selection and recording share the kernel lock.
func (k *RealKernel) TraceQuery(ctx context.Context, query string) (*mangle.DerivationTrace, error) {
	trace, _, err := k.traceQuery(ctx, query)
	return trace, err
}

// traceQuery returns the original store atoms in root order for Cortex merging.
// A live external result has no associated store atom.
func (k *RealKernel) traceQuery(ctx context.Context, query string) (*mangle.DerivationTrace, []ast.Atom, error) {
	start := time.Now()
	trace := &mangle.DerivationTrace{Query: query, Timestamp: start}
	var roots []ast.Atom
	_, err := k.queryContext(ctx, query, func(facts []Fact, atoms []ast.Atom) error {
		roots = atoms
		return k.traceResultsLocked(ctx, trace, facts, atoms)
	})
	if err != nil {
		return nil, nil, err
	}
	trace.TotalFacts = len(trace.RootNodes)
	trace.Duration = time.Since(start)
	return trace, roots, nil
}

func (k *RealKernel) traceResultsLocked(ctx context.Context, trace *mangle.DerivationTrace, facts []Fact, atoms []ast.Atom) error {
	// A staged assertion may change the EDB while ordinary reads still see
	// the previous fixpoint. A fresh replay cannot explain that snapshot.
	clean := k.cone != nil && k.proofReplayReadyLocked()
	slices := make(map[ast.PredicateSym]*proofSlice)
	base := k.traceBaseWitnessLocked()
	for i, fact := range facts {
		if err := ctx.Err(); err != nil {
			return err
		}
		if clean && i < len(atoms) {
			goal := atoms[i]
			pred := goal.Predicate
			slice, known := slices[pred]
			if !known {
				// A replay error leaves the observed row with unknown support.
				slice, _ = k.proofSliceLocked(goal, true)
				slices[pred] = slice
			}
			if slice != nil && slice.store.Contains(goal) {
				proof, err := mangle.BuildRecordedTraceProof(slice.recorder, slice.store, goal, provenance.Options{MaxDepth: maxTraceDepth, MaxProofs: 1})
				if err == nil {
					mangle.AppendRecordedProof(trace, proof, base)
					// Keep the public Query representation for callers.
					// FactText retains exact literal types for renderers.
					trace.RootNodes[len(trace.RootNodes)-1].Fact = convertCoreFactToMangle(fact)
					continue
				}
			}
		}
		var factText string
		if i < len(atoms) {
			factText = mangle.TraceFactText(atoms[i])
		}
		root := &mangle.DerivationNode{
			ID:        fmt.Sprintf("trace_unknown_%d", i),
			Fact:      convertCoreFactToMangle(fact),
			FactText:  factText,
			Source:    mangle.SourceUnknown,
			Partial:   true,
			Timestamp: trace.Timestamp,
		}
		trace.RootNodes = append(trace.RootNodes, root)
		trace.AllNodes = append(trace.AllNodes, root)
	}
	return ctx.Err()
}

// The recorder's fallback considers any present row with no events an EDB
// leaf. Check exact retained atoms so a gap in recording cannot invent a base
// witness, and a mixed base/derived predicate can still have true base rows.
func (k *RealKernel) traceBaseWitnessLocked() func(ast.Atom) bool {
	initial := make(map[string][]ast.Atom)
	if k.programInfo != nil {
		for _, atom := range k.programInfo.InitialFacts {
			initial[atom.Predicate.Symbol] = append(initial[atom.Predicate.Symbol], atom)
		}
	}
	byPred := make(map[string]map[uint64][]ast.Atom)
	return func(goal ast.Atom) bool {
		pred := goal.Predicate.Symbol
		index, seen := byPred[pred]
		if !seen {
			index = make(map[uint64][]ast.Atom)
			byPred[pred] = index
			held, err := k.edbAtomsOfLocked(map[string]struct{}{pred: {}})
			if err != nil {
				return false
			}
			for _, atoms := range [][]ast.Atom{held, initial[pred]} {
				for _, atom := range atoms {
					index[atom.Hash()] = append(index[atom.Hash()], atom)
				}
			}
		}
		for _, atom := range index[goal.Hash()] {
			if atom.Equals(goal) {
				return true
			}
		}
		return false
	}
}

func convertCoreFactToMangle(f Fact) mangle.Fact {
	return mangle.Fact{
		Predicate: f.Predicate,
		Args:      f.Args,
		Timestamp: time.Now(),
	}
}
