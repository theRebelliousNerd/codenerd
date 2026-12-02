package mangle

import (
	"codeberg.org/TauCeti/mangle-go/ast"
	"codeberg.org/TauCeti/mangle-go/factstore"
	"codeberg.org/TauCeti/mangle-go/provenance"
)

// BuildRecordedTraceProof returns the first verified proof for a trace root.
func BuildRecordedTraceProof(rec *provenance.MemoryRecorder, store factstore.ReadOnlyFactStore, goal ast.Atom, opts provenance.Options) (*provenance.ProofNode, error) {
	proofs, err := BuildRecordedProofs(rec, store, goal, opts)
	if err != nil {
		return nil, err
	}
	return proofs[0], nil
}

// BuildRecordedProofs checks typed goals and every displayed premise against
// the recorder, returning the valid alternatives in their original order. The
// upstream builder memoizes by hash, so an unchecked premise can identify a
// different same-hash atom even when the root matches.
func BuildRecordedProofs(rec *provenance.MemoryRecorder, store factstore.ReadOnlyFactStore, goal ast.Atom, opts provenance.Options) ([]*provenance.ProofNode, error) {
	proofs, err := provenance.BuildFromRecording(rec, store, goal, opts)
	if err != nil {
		return nil, err
	}
	checked := make(map[*provenance.ProofNode]bool)
	var valid func(*provenance.ProofNode) bool
	valid = func(proof *provenance.ProofNode) bool {
		if checked[proof] {
			return true
		}
		if !proof.Fact.IsGround() {
			return false
		}
		if proof.Rule != nil && len(proof.Premises) > 0 {
			matched := false
			for _, event := range rec.EventsFor(proof.Fact) {
				if &event.Rule == proof.Rule {
					matched = matchesRecordedPremises(event, proof.Premises)
					break
				}
			}
			if !matched {
				return false
			}
		}
		for _, premise := range proof.Premises {
			if premise != nil && !valid(premise) {
				return false
			}
		}
		checked[proof] = true
		return true
	}
	verified := proofs[:0]
	for _, proof := range proofs {
		if proof.Fact.Equals(goal) && valid(proof) {
			verified = append(verified, proof)
		}
	}
	if len(verified) == 0 {
		return nil, provenance.ErrNoProof
	}
	return verified, nil
}

func matchesRecordedPremises(event *provenance.Event, premises []*provenance.ProofNode) bool {
	if event.Kind == provenance.EventDo {
		// Aggregate premises are sorted by proof ID, not their input order.
		input := make(map[uint64][]ast.Atom)
		for _, atom := range event.InputFacts {
			hash := atom.Hash()
			input[hash] = append(input[hash], atom)
		}
		for _, p := range premises {
			if p == nil || p.Kind == provenance.KindAbsence {
				return false
			}
			hash := p.Fact.Hash()
			bucket := input[hash]
			matched := false
			for i, atom := range bucket {
				if atom.Equals(p.Fact) {
					bucket[i] = bucket[len(bucket)-1]
					input[hash] = bucket[:len(bucket)-1]
					matched = true
					break
				}
			}
			if !matched {
				return false
			}
		}
		return true
	}

	// Other proof premises retain the rule's order, with unavailable evidence
	// omitted. Each displayed fact must match the corresponding typed witness.
	next := 0
	match := func(atom ast.Atom, absence bool) {
		p := premises[next]
		if p != nil && (p.Kind == provenance.KindAbsence) == absence && p.Fact.Equals(atom) {
			next++
		}
	}
	for i, term := range event.Rule.Premises {
		if next == len(premises) {
			break
		}
		switch p := term.(type) {
		case ast.Atom:
			if event.Kind == provenance.EventLet {
				match(p.ApplySubst(event.Row).(ast.Atom), false)
			} else if i < len(event.PremiseFacts) {
				match(event.PremiseFacts[i], false)
			}
		case ast.NegAtom:
			if event.Kind == provenance.EventRule {
				match(p.Atom.ApplySubst(event.Subst).(ast.Atom), true)
			}
		}
	}
	return next == len(premises)
}
