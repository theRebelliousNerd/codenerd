package store

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"

	"codenerd/internal/logging"
)

// DeepWorldFile holds one file's cached deep generation. A corrupt generation
// carries no partial facts and must be retired using live-state recovery.
type DeepWorldFile struct {
	Facts       []WorldFactInput
	Fingerprint string
	Corrupt     bool
}

// Keep each query below SQLite's portable parameter limit, regardless of the
// limit compiled into the driver. A read transaction gives multiple chunks
// a single SQLite snapshot, even when another handle can publish separately.
const deepWorldReadBatchSize = 256

type deepWorldQueryer interface {
	Query(string, ...any) (*sql.Rows, error)
}

// LoadDeepWorldFiles returns only requested paths with cached deep rows.
// Corruption is reported per owner. Operational failures return no partial map.
func (s *LocalStore) LoadDeepWorldFiles(paths []string) (map[string]DeepWorldFile, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	timer := logging.StartTimer(logging.CategoryStore, "LoadDeepWorldFiles")
	defer timer.Stop()

	unique := make([]string, 0, len(paths))
	seen := make(map[string]struct{}, len(paths))
	for _, path := range paths {
		if _, duplicate := seen[path]; !duplicate {
			seen[path] = struct{}{}
			unique = append(unique, path)
		}
	}

	s.mu.RLock()
	defer s.mu.RUnlock()
	var query deepWorldQueryer = s.db
	var tx *sql.Tx
	if len(unique) > deepWorldReadBatchSize {
		var err error
		tx, err = s.db.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
		if err != nil {
			return nil, err
		}
		defer tx.Rollback()
		query = tx
	}

	out := make(map[string]DeepWorldFile)
	for batch := range slices.Chunk(unique, deepWorldReadBatchSize) {
		if err := readDeepWorldFiles(query, batch, out); err != nil {
			return nil, err
		}
	}
	if tx != nil {
		if err := tx.Commit(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func readDeepWorldFiles(query deepWorldQueryer, paths []string, out map[string]DeepWorldFile) error {
	args := make([]any, len(paths))
	for i, path := range paths {
		args[i] = path
	}
	placeholders := strings.Repeat("?,", len(paths)-1) + "?"
	rows, err := query.Query(
		"SELECT path, predicate, args, fingerprint FROM world_facts WHERE path IN ("+placeholders+") AND depth = 'deep'",
		args...,
	)
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var path, pred, fingerprint string
		var encoded []byte
		if err := rows.Scan(&path, &pred, &encoded, &fingerprint); err != nil {
			if path == "" {
				return fmt.Errorf("read deep cache owner: %w", err)
			}
			out[path] = DeepWorldFile{Corrupt: true}
			continue
		}
		current := out[path]
		if current.Corrupt {
			continue
		}
		args, err := DecodeFactArgsBinary(encoded)
		if err != nil || (len(current.Facts) > 0 && current.Fingerprint != fingerprint) {
			out[path] = DeepWorldFile{Corrupt: true}
			continue
		}
		current.Fingerprint = fingerprint
		current.Facts = append(current.Facts, WorldFactInput{Predicate: pred, Args: args})
		out[path] = current
	}
	return rows.Err()
}
