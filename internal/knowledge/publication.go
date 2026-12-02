package knowledge

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strings"

	"codenerd/internal/store"
)

const acquisitionOwnersSchema = `CREATE TABLE IF NOT EXISTS knowledge_acquisition_atoms (
	source TEXT NOT NULL,
	subject TEXT NOT NULL,
	atom_id INTEGER PRIMARY KEY,
	CHECK(atom_id > 0)
);
CREATE INDEX IF NOT EXISTS knowledge_acquisition_owner ON knowledge_acquisition_atoms(source, subject);
CREATE TABLE IF NOT EXISTS knowledge_legacy_ambiguity (concept TEXT PRIMARY KEY)`

// Freeze ambiguous legacy concepts before replacing receipts. Otherwise one
// owner's new concept label could make an old shared label seem unambiguous.
const rememberLegacyAmbiguity = `WITH RECURSIVE claim(source, subject, concept, rest) AS (
	SELECT source, subject, '', concepts || char(10) FROM knowledge_acquisitions a
	WHERE concepts != '' AND NOT EXISTS (
		SELECT 1 FROM knowledge_acquisition_atoms o WHERE o.source=a.source AND o.subject=a.subject)
	UNION ALL
	SELECT source, subject, substr(rest, 1, instr(rest, char(10))-1), substr(rest, instr(rest, char(10))+1)
	FROM claim WHERE rest != ''
)
INSERT OR IGNORE INTO knowledge_legacy_ambiguity(concept)
SELECT concept FROM (SELECT DISTINCT source, subject, concept FROM claim WHERE concept != '')
GROUP BY concept HAVING COUNT(*)>1`

// Only complete, materialized receipts can suppress a new acquisition. A
// legacy receipt lacks row IDs and is retried to establish exact ownership.
func heldAcquisitions(ctx context.Context, db *sql.DB) (map[string]map[string]string, error) {
	rows, err := db.QueryContext(ctx, `SELECT a.source, a.subject, a.version
		FROM knowledge_acquisitions a
		JOIN knowledge_acquisition_atoms o ON a.source=o.source AND a.subject=o.subject
		LEFT JOIN knowledge_atoms k ON k.id=o.atom_id
		LEFT JOIN knowledge_acquisition_retired_atoms retired ON retired.atom_id=o.atom_id
		WHERE a.status='acquired' AND a.atoms>0
		GROUP BY a.source, a.subject
		HAVING COUNT(*)=a.atoms AND COUNT(CASE WHEN k.id IS NOT NULL OR retired.atom_id IS NOT NULL THEN 1 END)=a.atoms`)
	if err != nil {
		return nil, fmt.Errorf("read held acquisitions: %w", err)
	}
	held := make(map[string]map[string]string)
	err = scanRows(rows, func(row *sql.Rows) error {
		var source, subject, version string
		if err := row.Scan(&source, &subject, &version); err != nil {
			return err
		}
		if held[subject] == nil {
			held[subject] = make(map[string]string)
		}
		held[subject][source] = version
		return nil
	})
	return held, err
}

func publishOutcome(ctx context.Context, tx *sql.Tx, insert func(store.KnowledgeAtom) (int64, error), atoms []Atom, out *Outcome, at string) (int, bool, error) {
	var prior string
	if err := tx.QueryRowContext(ctx, `SELECT concepts FROM knowledge_acquisitions WHERE source=? AND subject=?`,
		out.Source, out.Subject).Scan(&prior); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, false, err
	}
	var priorConcepts []string
	if prior != "" {
		priorConcepts = strings.Split(prior, "\n")
	}
	retired := false
	if out.Status == StatusAcquired {
		var err error
		retired, err = retireAcquisition(ctx, tx, *out, priorConcepts)
		if err != nil {
			return 0, false, err
		}
		out.Concepts = nil
		seen := make(map[[2]string]bool, len(atoms))
		for _, atom := range atoms {
			key := [2]string{atom.Concept, atom.Content}
			if seen[key] {
				continue
			}
			seen[key] = true
			if strings.TrimSpace(atom.Concept) == "" || strings.ContainsRune(atom.Concept, '\n') ||
				strings.TrimSpace(atom.Content) == "" || strings.TrimSpace(atom.Source) == "" ||
				math.IsNaN(atom.Confidence) || math.IsInf(atom.Confidence, 0) {
				return 0, false, fmt.Errorf("invalid atom %q", atom.Concept)
			}
			id, err := insert(store.KnowledgeAtom{Concept: atom.Concept, Content: atom.Content, Confidence: atom.Confidence, Source: atom.Source})
			if err != nil {
				return 0, false, fmt.Errorf("store %s: %w", atom.Concept, err)
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO knowledge_acquisition_atoms (source,subject,atom_id) VALUES (?,?,?)`,
				out.Source, out.Subject, id); err != nil {
				return 0, false, err
			}
			out.Concepts = append(out.Concepts, atom.Concept)
		}
		out.Atoms = len(out.Concepts)
	} else {
		out.Concepts = priorConcepts
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO knowledge_acquisitions (source, subject, status, atoms, detail, attempted_at, concepts, version) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(source, subject) DO UPDATE SET status = excluded.status, atoms = excluded.atoms, detail = excluded.detail, attempted_at = excluded.attempted_at, concepts = excluded.concepts, version = excluded.version`,
		out.Source, out.Subject, out.Status, out.Atoms, out.Detail, at, strings.Join(out.Concepts, "\n"), out.Version)
	return out.Atoms, retired, err
}

type ownedAtom struct {
	id               int64
	concept, content string
}

func retireAcquisition(ctx context.Context, tx *sql.Tx, out Outcome, prior []string) (bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT o.atom_id, COALESCE(k.concept,''), COALESCE(k.content,'')
		FROM knowledge_acquisition_atoms o LEFT JOIN knowledge_atoms k ON k.id=o.atom_id
		WHERE o.source=? AND o.subject=?`, out.Source, out.Subject)
	if err != nil {
		return false, err
	}
	var atoms []ownedAtom
	if err := scanRows(rows, func(row *sql.Rows) error {
		var atom ownedAtom
		if err := row.Scan(&atom.id, &atom.concept, &atom.content); err != nil {
			return err
		}
		atoms = append(atoms, atom)
		return nil
	}); err != nil {
		return false, err
	}
	if len(atoms) == 0 {
		atoms, err = legacyOwnedAtoms(ctx, tx, out, prior)
		if err != nil {
			return false, err
		}
	}
	for _, atom := range atoms {
		if _, err := tx.ExecContext(ctx, `DELETE FROM knowledge_atoms WHERE id=?`, atom.id); err != nil {
			return false, err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM vectors
			WHERE CASE WHEN json_valid(metadata) THEN json_extract(metadata,'$.content_type')='knowledge_atom' ELSE 0 END
			AND (json_extract(metadata,'$.knowledge_atom_id')=? OR (
				json_extract(metadata,'$.knowledge_atom_id') IS NULL AND json_extract(metadata,'$.concept')=? AND content=?
				AND NOT EXISTS (SELECT 1 FROM knowledge_atoms WHERE concept=? AND content=?)))`,
			atom.id, atom.concept, atom.content, atom.concept, atom.content); err != nil {
			return false, err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM knowledge_acquisition_retired_atoms WHERE atom_id IN (
		SELECT atom_id FROM knowledge_acquisition_atoms WHERE source=? AND subject=?)`, out.Source, out.Subject); err != nil {
		return false, err
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM knowledge_acquisition_atoms WHERE source=? AND subject=?`, out.Source, out.Subject)
	return len(atoms) > 0, err
}

// Old receipts describe concepts rather than IDs. Retire a legacy atom only
// when one receipt claims the concept and one matching producer row remains.
// Leave ambiguous rows available rather than deleting another owner's source.
func legacyOwnedAtoms(ctx context.Context, tx *sql.Tx, out Outcome, prior []string) ([]ownedAtom, error) {
	var atoms []ownedAtom
	seen := make(map[string]bool)
	for _, concept := range prior {
		if concept == "" || seen[concept] {
			continue
		}
		seen[concept] = true
		var receipts int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM knowledge_acquisitions
			WHERE instr(char(10)||concepts||char(10),char(10)||?||char(10))>0
			AND NOT EXISTS (SELECT 1 FROM knowledge_legacy_ambiguity a WHERE a.concept=?)`, concept, concept).Scan(&receipts); err != nil {
			return nil, err
		}
		if receipts != 1 {
			continue
		}
		rows, err := tx.QueryContext(ctx, `SELECT k.id,k.content,COALESCE(k.source,'') FROM knowledge_atoms k
			LEFT JOIN knowledge_acquisition_atoms o ON o.atom_id=k.id WHERE k.concept=? AND o.atom_id IS NULL`, concept)
		if err != nil {
			return nil, err
		}
		var matches []ownedAtom
		if err := scanRows(rows, func(row *sql.Rows) error {
			a := ownedAtom{concept: concept}
			var source string
			if err := row.Scan(&a.id, &a.content, &source); err != nil {
				return err
			}
			if source == out.Source || SourceFamily(source) == out.Source || SourceKind(source) == out.Source {
				matches = append(matches, a)
			}
			return nil
		}); err != nil {
			return nil, err
		}
		if len(matches) == 1 {
			atoms = append(atoms, matches[0])
		}
	}
	return atoms, nil
}
