package main

import (
	"errors"
	"testing"

	"codenerd/internal/atomjudge"
	"codenerd/internal/prompt"
)

func TestApplyScoresPreservesCurrentRecordsOnPartialRescore(t *testing.T) {
	atoms := []*prompt.PromptAtom{{ID: "a", ContentHash: "a"}, {ID: "b", ContentHash: "b"}}
	prior := prompt.ImportanceRecord{ContentHash: "a", Level: prompt.ImportanceStyle}
	ledger := &prompt.ImportanceLedger{Scale: "scale", Model: "jev-v1", Atoms: map[string]prompt.ImportanceRecord{"a": prior}}
	next := prompt.ImportanceRecord{ContentHash: "b", Level: prompt.ImportanceCorrectness, Score: 3}
	results := []atomjudge.ImportanceResult{{AtomID: "a", Err: errors.New("timed out")}, {AtomID: "b", Record: next, Model: "jev-v1"}}
	_, failures, err := applyScores(ledger, ledger.Scale, atoms, results)
	if err != nil || len(failures) != 1 || ledger.Atoms["a"].Level != prior.Level || ledger.Atoms["b"].Level != next.Level {
		t.Fatalf("partial same-model update lost scores: %+v (%v, %v)", ledger, failures, err)
	}
}

func TestApplyScoresRejectsMixedModelProvenance(t *testing.T) {
	atoms := []*prompt.PromptAtom{{ID: "a", ContentHash: "a"}, {ID: "b", ContentHash: "b"}}
	prior := prompt.ImportanceRecord{ContentHash: "a", Level: prompt.ImportanceStyle}
	ledger := &prompt.ImportanceLedger{Scale: "scale", Model: "jev-v1", Atoms: map[string]prompt.ImportanceRecord{"a": prior}}
	next := prompt.ImportanceRecord{ContentHash: "b", Level: prompt.ImportanceCorrectness, Score: 3}
	results := []atomjudge.ImportanceResult{{AtomID: "b", Record: next, Model: "jev-v2"}}
	if _, _, err := applyScores(ledger, ledger.Scale, atoms, results); err == nil || ledger.Model != "jev-v1" || len(ledger.Atoms) != 1 {
		t.Fatalf("mixed model checkpoint changed the ledger: %+v (%v)", ledger, err)
	}
	results = append(results, atomjudge.ImportanceResult{AtomID: "a", Record: prior, Model: "jev-v2"})
	if _, _, err := applyScores(ledger, ledger.Scale, atoms, results); err != nil || ledger.Model != "jev-v2" || len(ledger.Atoms) != 2 {
		t.Fatalf("complete rescore failed: %+v (%v)", ledger, err)
	}
}
