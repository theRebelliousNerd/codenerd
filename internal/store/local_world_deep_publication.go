package store

import (
	"fmt"
)

const deepPublicationDepth = "deep-publication"
const deepPublicationMarker = ""
const deepPublicationCorrupt = ":corrupt-predecessor"

type DeepPublication struct {
	Generation  string
	Fingerprint string
}

// LockDeepProjection serializes deep preparation and application on one
// store handle. The caller releases it before returning.
func (s *LocalStore) LockDeepProjection() func() {
	s.deepProjection.Lock()
	return s.deepProjection.Unlock
}

// LoadDeepRetractions returns exact unacknowledged atoms and the most
// recent prepared generation. The marker remains after acknowledgement.
func (s *LocalStore) LoadDeepRetractions(path string) ([]WorldFactInput, string, bool, error) {
	rows, generation, err := s.LoadWorldFactsForFile(path, deepPublicationDepth)
	if err != nil {
		return nil, "", false, err
	}
	facts := rows[:0]
	corruptPredecessor := false
	for _, row := range rows {
		switch row.Predicate {
		case deepPublicationMarker:
		case deepPublicationCorrupt:
			corruptPredecessor = true
		default:
			facts = append(facts, row)
		}
	}
	return facts, generation, corruptPredecessor, nil
}

// DeepRetractionUpdate bundles exact prior rows and any unresolved
// predecessor so the recovery obligation survives process restart.
func DeepRetractionUpdate(path, generation string, facts []WorldFactInput, corrupt bool) FileUpdates {
	facts = append(facts, WorldFactInput{Predicate: deepPublicationMarker})
	if corrupt {
		facts = append(facts, WorldFactInput{Predicate: deepPublicationCorrupt})
	}
	return FileUpdates{Meta: WorldFileMeta{Path: path, Fingerprint: generation}, Facts: facts}
}

// StageDeepWorldFacts installs the measured cache and preserves the exact
// prior atoms needed for a later kernel publication in one transaction.
func (s *LocalStore) StageDeepWorldFacts(updates, journal []FileUpdates) error {
	return s.replaceWorldFactSets("deep", updates, journal)
}

// VerifyDeepPublication rejects an out-of-order result before live facts
// change. The caller holds LockDeepProjection for verification and apply.
func (s *LocalStore) VerifyDeepPublication(generations map[string]DeepPublication) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for path, want := range generations {
		var actual DeepPublication
		err := s.db.QueryRow(`SELECT
			COALESCE((SELECT fingerprint FROM world_facts WHERE path = ? AND depth = ? AND predicate = ?), ''),
			COALESCE((SELECT fingerprint FROM world_facts WHERE path = ? AND depth = 'deep' LIMIT 1), '')`,
			path, deepPublicationDepth, deepPublicationMarker, path).Scan(&actual.Generation, &actual.Fingerprint)
		if err != nil {
			return fmt.Errorf("read deep publication generation for %s: %w", path, err)
		}
		if actual != want {
			return fmt.Errorf("deep publication for %s was superseded; rescan before applying", path)
		}
	}
	return nil
}

// AcknowledgeDeepPublication retires the replay data only after kernel
// publication succeeds. A later generation cannot lose its retractions
// to an acknowledgement of an earlier one.
func (s *LocalStore) AcknowledgeDeepPublication(generations map[string]string) error {
	if len(generations) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for path, generation := range generations {
		if generation == "" {
			continue
		}
		if _, err := tx.Exec("DELETE FROM world_facts WHERE path = ? AND depth = ? AND fingerprint = ? AND predicate != ?",
			path, deepPublicationDepth, generation, deepPublicationMarker); err != nil {
			return fmt.Errorf("acknowledge deep publication for %s: %w", path, err)
		}
	}
	return tx.Commit()
}
