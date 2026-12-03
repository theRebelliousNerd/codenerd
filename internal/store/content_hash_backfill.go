package store

import (
	"database/sql"
	"errors"
	"fmt"
	"math"

	"codenerd/internal/logging"
)

const unhashedKnowledgeAtom = `(content_hash IS NULL OR content_hash = '')`
const validHashInputs = ` AND concept IS NOT NULL AND content IS NOT NULL`

func backfillKnowledgeAtomHashes(db *sql.DB, hasID bool) (int, error) {
	var needed bool
	if err := db.QueryRow(`SELECT EXISTS(SELECT 1 FROM knowledge_atoms WHERE ` + unhashedKnowledgeAtom + validHashInputs + `)`).Scan(&needed); err != nil {
		return 0, fmt.Errorf("look for missing knowledge atom hashes: %w", err)
	}
	if !needed {
		return 0, nil
	}

	identity := "_rowid_"
	if hasID {
		identity = "id"
	}

	tx, err := db.Begin()
	if err != nil {
		return 0, fmt.Errorf("begin knowledge hash backfill: %w", err)
	}
	defer tx.Rollback()
	// A SQLite UPDATE opens the write transaction even when it touches no
	// rows. Reserve the writer before reading any content. A deferred read
	// followed by a write would otherwise risk a stale snapshot upgrade.
	if _, err := tx.Exec(`UPDATE knowledge_atoms SET content_hash = content_hash WHERE 0`); err != nil {
		return 0, fmt.Errorf("reserve writer for knowledge hash backfill: %w", err)
	}

	candidate, err := tx.Prepare(knowledgeHashCandidateQuery(identity))
	if err != nil {
		return 0, fmt.Errorf("prepare knowledge hash candidate read: %w", err)
	}
	defer candidate.Close()
	update, err := tx.Prepare(`UPDATE knowledge_atoms SET content_hash = ? WHERE ` + identity + ` = ? AND ` + unhashedKnowledgeAtom)
	if err != nil {
		return 0, fmt.Errorf("prepare knowledge hash update: %w", err)
	}
	defer update.Close()

	updated, skipped := 0, 0
	for lowerBound := int64(math.MinInt64); ; {
		var id int64
		var concept, content string
		err := candidate.QueryRow(lowerBound).Scan(&id, &concept, &content)
		if errors.Is(err, sql.ErrNoRows) {
			break
		}
		if err != nil {
			return 0, fmt.Errorf("read knowledge hash candidate: %w", err)
		}
		written, err := writeKnowledgeAtomHash(tx, update, id, ComputeContentHash(concept, content))
		if err != nil {
			return 0, err
		}
		updated += written
		if written == 0 {
			skipped++
		}
		if id == math.MaxInt64 {
			break
		}
		lowerBound = id + 1
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit knowledge hash backfill: %w", err)
	}
	logging.Store("Backfilled knowledge atom content hashes: updated=%d, skipped=%d", updated, skipped)
	return updated, nil
}

func knowledgeHashCandidateQuery(identity string) string {
	// Keep the missing-hash test as a filter. SQLite can otherwise turn its
	// OR into two content_hash index scans and sort their combined results at
	// every cursor step. The identity range provides the next row in order.
	return `SELECT ` + identity + `, concept, content FROM knowledge_atoms WHERE CASE WHEN ` +
		unhashedKnowledgeAtom + ` THEN 1 ELSE 0 END` + validHashInputs +
		` AND ` + identity + ` >= ? ORDER BY ` + identity + ` LIMIT 1`
}

func writeKnowledgeAtomHash(tx *sql.Tx, update *sql.Stmt, id int64, hash string) (int, error) {
	// SQLite's FAIL conflict mode can retain a partial statement change.
	// Roll back the row before continuing, and stop if SQLite instead ended
	// the entire transaction. Later statements must never write autocommit.
	if _, err := tx.Exec(`SAVEPOINT knowledge_hash_row`); err != nil {
		return 0, fmt.Errorf("begin knowledge hash update for atom %d: %w", id, err)
	}
	result, updateErr := update.Exec(hash, id)
	if updateErr != nil {
		if _, err := tx.Exec(`ROLLBACK TO knowledge_hash_row`); err != nil {
			return 0, fmt.Errorf("roll back knowledge hash update for atom %d: %w", id, errors.Join(updateErr, err))
		}
		logging.Get(logging.CategoryStore).Warn("Failed to update hash for atom %d: %v", id, updateErr)
	}
	if _, err := tx.Exec(`RELEASE knowledge_hash_row`); err != nil {
		return 0, fmt.Errorf("finish knowledge hash update for atom %d: %w", id, err)
	}
	if updateErr != nil {
		return 0, nil
	}
	written, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("count knowledge hash update for atom %d: %w", id, err)
	}
	return int(written), nil
}
