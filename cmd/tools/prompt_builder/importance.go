package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"codenerd/internal/atomicfile"
	"codenerd/internal/atomjudge"
	"codenerd/internal/config"
	"codenerd/internal/prompt"
	"codenerd/internal/typesafe"
)

// importanceParallel bounds the concurrent Jev requests while scoring.
const importanceParallel = 4

// importanceOf is an atom's build-time level as the corpus column stores it:
// NULL when the ledger holds no score for exactly this content.
func importanceOf(ledger *prompt.ImportanceLedger, atom *prompt.PromptAtom) any {
	level, ok := ledger.Lookup(atom.ID, atom.ContentHash)
	if !ok {
		return nil
	}
	return int64(level)
}

// runScoreImportance asks Jev the importance Score for every embedded atom the
// ledger does not cover (all of them with rescoreAll, or when the question's
// fingerprint changed) and rewrites the ledger. Atoms whose request failed
// stay out of the ledger and are listed; the run then fails.
func runScoreImportance(ctx context.Context, configPath, ledgerPath string, rescoreAll bool) error {
	cfg, err := config.LoadUserConfig(configPath)
	if err != nil {
		return fmt.Errorf("load %s: %w", configPath, err)
	}
	client, err := typesafe.FromConfig(cfg.TypeSafe)
	if err != nil {
		return err
	}
	if client == nil {
		return errors.New("no typesafe section in " + configPath + "; importance needs Jev")
	}
	corpus, err := prompt.LoadEmbeddedCorpus()
	if err != nil {
		return err
	}
	ledger := &prompt.ImportanceLedger{Atoms: map[string]prompt.ImportanceRecord{}}
	if data, err := os.ReadFile(ledgerPath); err == nil {
		if ledger, err = prompt.ParseImportanceLedger(data); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	scale := atomjudge.ImportanceScaleFingerprint()
	atoms := corpus.All()
	todo := atomjudge.StaleAtoms(ledger, atoms)
	if rescoreAll {
		todo = atoms
	}
	fmt.Printf("[..] scoring %d of %d atoms with %s\n", len(todo), len(atoms), client.Model())
	start := time.Now()
	results := atomjudge.ScoreImportance(ctx, client, todo, importanceParallel)
	levels, failed, err := applyScores(ledger, scale, atoms, results)
	if err != nil {
		return err
	}
	ledger.Scale = scale
	out, err := ledger.MarshalIndent()
	if err != nil {
		return err
	}
	if err := atomicfile.WriteFilePreservingMode(ledgerPath, out, 0o644); err != nil {
		return err
	}
	var dist []string
	for l := prompt.ImportanceStyle; l <= prompt.ImportanceCritical; l++ {
		dist = append(dist, fmt.Sprintf("%s=%d", l, levels[l]))
	}
	fmt.Printf("[OK] scored %d in %s (%s); ledger holds %d of %d atoms\n",
		len(results)-len(failed), time.Since(start).Round(time.Millisecond), strings.Join(dist, " "), len(ledger.Atoms), len(atoms))
	return scoreFailures(failed)
}

// applyScores preserves every still-current, same-model record during a
// partial checkpoint. A ledger stores one model ID for the whole table, so an
// incremental request that crosses a model revision requires a full rescore.
func applyScores(ledger *prompt.ImportanceLedger, scale string, atoms []*prompt.PromptAtom, results []atomjudge.ImportanceResult) (map[prompt.ImportanceLevel]int, []string, error) {
	live := make(map[string]string, len(atoms))
	current := 0
	for _, a := range atoms {
		live[a.ID] = a.ContentHash
		if _, ok := ledger.Lookup(a.ID, a.ContentHash); ok && ledger.Scale == scale {
			current++
		}
	}

	model := ""
	levels := map[prompt.ImportanceLevel]int{}
	scores := make(map[string]prompt.ImportanceRecord, len(results))
	var failed []string
	for _, r := range results {
		if r.Err != nil {
			failed = append(failed, fmt.Sprintf("%s: %v", r.AtomID, r.Err))
			continue
		}
		if r.Model == "" {
			failed = append(failed, r.AtomID+": reply lacks model provenance")
			continue
		}
		if model != "" && model != r.Model {
			return nil, nil, fmt.Errorf("Jev model changed during scoring: %s and %s; ledger was preserved", model, r.Model)
		}
		model = r.Model
		levels[r.Record.Level]++
		scores[r.AtomID] = r.Record
	}
	if len(scores) == 0 && len(failed) > 0 {
		return nil, nil, scoreFailures(failed)
	}
	if current > 0 && model != "" && ledger.Model != model && len(scores) != len(live) {
		return nil, nil, fmt.Errorf("ledger uses model %q but new scores use %q; run -rescore-all to update every atom together", ledger.Model, model)
	}

	for id, record := range ledger.Atoms {
		if ledger.Scale != scale || live[id] != record.ContentHash {
			delete(ledger.Atoms, id)
		}
	}
	for id, record := range scores {
		ledger.Atoms[id] = record
	}
	if model != "" {
		ledger.Model = model
	}
	return levels, failed, nil
}

func scoreFailures(failed []string) error {
	if len(failed) == 0 {
		return nil
	}
	sort.Strings(failed)
	return fmt.Errorf("%d atoms not scored:\n  %s", len(failed), strings.Join(failed, "\n  "))
}
