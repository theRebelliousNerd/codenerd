package store

import (
	"context"
	"database/sql"

	"codenerd/internal/logging"
)

// PublishKnowledgeAtoms commits canonical rows and caller-owned receipts in a
// transaction. The insert function returns the canonical ID needed to record
// exact ownership. The callback reports whether it retired prior rows so ANN
// ghosts can be purged. Semantic indexing follows commit and tolerates provider
// failure as in StoreKnowledgeAtomWithEmbedding.
func (s *LocalStore) PublishKnowledgeAtoms(ctx context.Context, publish func(*sql.Tx, func(KnowledgeAtom) (int64, error)) (bool, error)) error {
	var atoms []KnowledgeAtom
	err := func() error {
		s.mu.Lock()
		defer s.mu.Unlock()
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		retired, err := publish(tx, func(atom KnowledgeAtom) (int64, error) {
			id, err := insertKnowledgeAtom(func(q string, args ...any) (sql.Result, error) {
				return tx.ExecContext(ctx, q, args...)
			}, atom)
			if err == nil {
				atom.ID = id
				atoms = append(atoms, atom)
			}
			return id, err
		})
		if err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		if retired && s.vectorExt.Load() && tableExists(s.db, "vec_index") {
			if _, err := s.db.Exec("DELETE FROM vec_index WHERE rowid NOT IN (SELECT id FROM vectors)"); err != nil {
				logging.Get(logging.CategoryStore).Warn("vec_index ghost purge after knowledge publication failed: %v", err)
			}
		}
		return nil
	}()
	if err != nil {
		return err
	}
	for _, atom := range atoms {
		s.embedKnowledgeAtom(ctx, atom)
	}
	return nil
}
