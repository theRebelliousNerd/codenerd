package store

import (
	"bytes"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"codenerd/internal/logging"
)

// =============================================================================
// WORLD MODEL CACHE (Fast + Deep AST facts)
// =============================================================================

// ErrCorruptWorldCache marks a cached generation that cannot be hydrated.
var ErrCorruptWorldCache = errors.New("corrupt world fact cache")

// WorldFileMeta stores per-file metadata for world cache invalidation.
type WorldFileMeta struct {
	Path        string
	Lang        string
	Size        int64
	ModTime     int64
	Hash        string
	Fingerprint string
}

// WorldFactInput is a lightweight fact carrier for world cache I/O.
// Predicate + Args mirror core/types.Fact without importing core.

// FileUpdates groups a file's metadata and its facts for batched operations.
type FileUpdates struct {
	Meta  WorldFileMeta
	Facts []WorldFactInput
}
type WorldFactInput struct {
	Predicate string
	Args      []any
}

// UpsertWorldFile stores or updates world_files metadata.
func (s *LocalStore) UpsertWorldFile(meta WorldFileMeta) error {
	timer := logging.StartTimer(logging.CategoryStore, "UpsertWorldFile")
	defer timer.Stop()

	s.mu.Lock()
	defer s.mu.Unlock()

	_, err := s.db.Exec(
		`INSERT INTO world_files (path, lang, size, modtime, hash, fingerprint, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, CURRENT_TIMESTAMP)
		 ON CONFLICT(path) DO UPDATE SET
		   lang = excluded.lang,
		   size = excluded.size,
		   modtime = excluded.modtime,
		   hash = excluded.hash,
		   fingerprint = excluded.fingerprint,
		   updated_at = CURRENT_TIMESTAMP`,
		meta.Path, meta.Lang, meta.Size, meta.ModTime, meta.Hash, meta.Fingerprint,
	)
	return err
}

// DeleteWorldFile removes world_files and all cached facts for a file.
func (s *LocalStore) DeleteWorldFile(path string) error {
	timer := logging.StartTimer(logging.CategoryStore, "DeleteWorldFile")
	defer timer.Stop()

	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.Exec("DELETE FROM world_facts WHERE path = ?", path); err != nil {
		return err
	}
	if _, err := tx.Exec("DELETE FROM world_files WHERE path = ?", path); err != nil {
		return err
	}
	return tx.Commit()
}

// ReplaceWorldFactsForFile replaces cached facts for a file at a given depth.
func (s *LocalStore) ReplaceWorldFactsForFile(path, depth, fingerprint string, facts []WorldFactInput) error {
	return s.ReplaceWorldFactsForFiles(depth, []FileUpdates{{
		Meta:  WorldFileMeta{Path: path, Fingerprint: fingerprint},
		Facts: facts,
	}})
}

// ReplaceWorldFactsForFiles replaces the requested fact sets in one SQLite
// transaction. Only Path and Fingerprint from each update's metadata are
// used. World file metadata and other depths remain untouched.
func (s *LocalStore) ReplaceWorldFactsForFiles(depth string, updates []FileUpdates) error {
	return s.replaceWorldFactSets(depth, updates, nil)
}

func (s *LocalStore) replaceWorldFactSets(depth string, updates, journal []FileUpdates) error {
	if len(updates) == 0 && len(journal) == 0 {
		return nil
	}
	timer := logging.StartTimer(logging.CategoryStore, "ReplaceWorldFactsForFile")
	defer timer.Stop()

	if depth == "" {
		depth = "fast"
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	del, err := tx.Prepare("DELETE FROM world_facts WHERE path = ? AND depth = ?")
	if err != nil {
		return err
	}
	defer del.Close()
	stmt, err := tx.Prepare(
		`INSERT OR REPLACE INTO world_facts (path, depth, fingerprint, predicate, args, updated_at)
		 VALUES (?, ?, ?, ?, ?, CURRENT_TIMESTAMP)`,
	)
	if err != nil {
		return err
	}
	defer stmt.Close()

	for _, set := range []struct {
		depth   string
		updates []FileUpdates
	}{{depth, updates}, {deepPublicationDepth, journal}} {
		for _, u := range set.updates {
			if _, err := del.Exec(u.Meta.Path, set.depth); err != nil {
				return fmt.Errorf("replace world facts for %s: %w", u.Meta.Path, err)
			}
			for _, f := range u.Facts {
				if _, err := stmt.Exec(u.Meta.Path, set.depth, u.Meta.Fingerprint, f.Predicate, EncodeFactArgsBinary(f.Args)); err != nil {
					return fmt.Errorf("replace world facts for %s: %w", u.Meta.Path, err)
				}
			}
		}
	}
	return tx.Commit()
}

// LoadWorldFactsForFile loads cached facts for a file at a given depth.
// Returns the facts and the stored fingerprint (empty if none).
func (s *LocalStore) LoadWorldFactsForFile(path, depth string) ([]WorldFactInput, string, error) {
	timer := logging.StartTimer(logging.CategoryStore, "LoadWorldFactsForFile")
	defer timer.Stop()

	if depth == "" {
		depth = "fast"
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	rows, err := s.db.Query(
		"SELECT predicate, args, fingerprint FROM world_facts WHERE path = ? AND depth = ?",
		path, depth,
	)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()

	var out []WorldFactInput
	var fp string
	for rows.Next() {
		var pred, fingerprint string
		var encoded []byte
		if err := rows.Scan(&pred, &encoded, &fingerprint); err != nil {
			return nil, "", fmt.Errorf("%w for %s at %s depth: %v", ErrCorruptWorldCache, path, depth, err)
		}
		if len(out) > 0 && fingerprint != fp {
			return nil, "", fmt.Errorf("%w for %s at %s depth: mixed fingerprints", ErrCorruptWorldCache, path, depth)
		}
		fp = fingerprint
		args, err := DecodeFactArgsBinary(encoded)
		if err != nil {
			return nil, "", fmt.Errorf("%w for %s at %s depth: %v", ErrCorruptWorldCache, path, depth, err)
		}
		out = append(out, WorldFactInput{Predicate: pred, Args: args})
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	return out, fp, nil
}

// LoadAllWorldFacts loads all cached facts for a given depth.
func (s *LocalStore) LoadAllWorldFacts(depth string) ([]WorldFactInput, error) {
	timer := logging.StartTimer(logging.CategoryStore, "LoadAllWorldFacts")
	defer timer.Stop()

	if depth == "" {
		depth = "fast"
	}

	start := time.Now()
	s.mu.RLock()
	defer s.mu.RUnlock()
	locked := time.Now()

	rows, err := s.db.Query(
		"SELECT path, fingerprint, predicate, args FROM world_facts WHERE depth = ? ORDER BY path",
		depth,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]WorldFactInput, 0)
	var previousPath, previousFingerprint []byte
	for rows.Next() {
		var pred string
		var path, fingerprint, encoded sql.RawBytes
		if err := rows.Scan(&path, &fingerprint, &pred, &encoded); err != nil {
			return nil, fmt.Errorf("%w at %s depth: %v", ErrCorruptWorldCache, depth, err)
		}
		if len(out) == 0 || !bytes.Equal(path, previousPath) {
			previousPath = append(previousPath[:0], path...)
			previousFingerprint = append(previousFingerprint[:0], fingerprint...)
		} else if !bytes.Equal(fingerprint, previousFingerprint) {
			return nil, fmt.Errorf("%w for %s at %s depth: mixed fingerprints", ErrCorruptWorldCache, path, depth)
		}
		args, err := DecodeFactArgsBinary(encoded)
		if err != nil {
			return nil, fmt.Errorf("%w for %s at %s depth: %v", ErrCorruptWorldCache, path, depth, err)
		}
		out = append(out, WorldFactInput{Predicate: pred, Args: args})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// A copy of a live 564k-row cache reads in 1.4 s; the boot measured
	// 5.9 s. Report the mutex wait apart from the read when it is slow.
	if total := time.Since(start); total >= worldWriteSlow {
		reportWorldCacheTiming(locked.Sub(start), "world cache read: %d rows in %v (store lock wait %v)",
			len(out), total.Round(time.Millisecond), locked.Sub(start).Round(time.Millisecond))
	}
	return out, nil
}

// UpdateWorldFilesAndFacts performs a batched upsert of world files and their facts.
func (s *LocalStore) UpdateWorldFilesAndFacts(depth string, updates []FileUpdates) error {
	return s.writeWorldFilesAndFacts(depth, updates, false, nil)
}

// ReplaceWorldFactsSnapshot commits one complete depth in place of its previous
// rows, including rows whose paths have disappeared.
func (s *LocalStore) ReplaceWorldFactsSnapshot(depth string, updates []FileUpdates) error {
	return s.writeWorldFilesAndFacts(depth, updates, true, nil)
}

// UpdateFastWorldFactsRetiringDeep publishes the new fast rows and retires
// superseded deep observations in the same database generation.
func (s *LocalStore) UpdateFastWorldFactsRetiringDeep(updates []FileUpdates, paths []string) error {
	return s.writeWorldFilesAndFacts("fast", updates, false, paths)
}

func (s *LocalStore) writeWorldFilesAndFacts(depth string, updates []FileUpdates, replace bool, retireDeep []string) error {
	if len(updates) == 0 && !replace && len(retireDeep) == 0 {
		return nil
	}

	timer := logging.StartTimer(logging.CategoryStore, "UpdateWorldFilesAndFacts")
	defer timer.Stop()

	if depth == "" {
		depth = "fast"
	}

	// The phases are timed apart: on a boot this call measured 13.3 s for
	// 989 files that a copy of the same database writes in 1.8 s, so the
	// difference is waiting (this store's mutex, or SQLite's write lock held
	// by another connection), and the log has to say which.
	phase := worldWritePhases{start: time.Now()}
	s.mu.Lock()
	defer s.mu.Unlock()
	phase.locked = time.Now()

	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if replace {
		if _, err := tx.Exec("DELETE FROM world_facts WHERE depth = ?", depth); err != nil {
			return err
		}
	}

	for _, path := range retireDeep {
		if _, err := tx.Exec("DELETE FROM world_facts WHERE depth = 'deep' AND path = ?", path); err != nil {
			return fmt.Errorf("retire deep cache for %s: %w", path, err)
		}
	}

	fileStmt, err := tx.Prepare(`
		INSERT INTO world_files (path, lang, size, modtime, hash, fingerprint, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, CURRENT_TIMESTAMP)
		 ON CONFLICT(path) DO UPDATE SET
		   lang = excluded.lang,
		   size = excluded.size,
		   modtime = excluded.modtime,
		   hash = excluded.hash,
		   fingerprint = excluded.fingerprint,
		   updated_at = CURRENT_TIMESTAMP`)
	if err != nil {
		return err
	}
	defer fileStmt.Close()

	delStmt, err := tx.Prepare("DELETE FROM world_facts WHERE path = ? AND depth = ?")
	if err != nil {
		return err
	}
	defer delStmt.Close()

	factStmt, err := tx.Prepare(`
		INSERT OR REPLACE INTO world_facts (path, depth, fingerprint, predicate, args, updated_at)
		 VALUES (?, ?, ?, ?, ?, CURRENT_TIMESTAMP)`)
	if err != nil {
		return err
	}
	defer factStmt.Close()

	rows := 0
	for i, u := range updates {
		if _, err := fileStmt.Exec(u.Meta.Path, u.Meta.Lang, u.Meta.Size, u.Meta.ModTime, u.Meta.Hash, u.Meta.Fingerprint); err != nil {
			return err
		}
		if i == 0 {
			// The first write takes SQLite's RESERVED lock; a busy wait for
			// another connection's write transaction lands here.
			phase.firstWrite = time.Now()
		}
		rows += len(u.Facts)

		if _, err := delStmt.Exec(u.Meta.Path, depth); err != nil {
			return err
		}

		for _, f := range u.Facts {
			if _, err := factStmt.Exec(u.Meta.Path, depth, u.Meta.Fingerprint, f.Predicate, EncodeFactArgsBinary(f.Args)); err != nil {
				return err
			}
		}
	}

	phase.written = time.Now()
	if err := tx.Commit(); err != nil {
		return err
	}
	phase.log(len(updates), rows)
	return nil
}

// worldWritePhases splits one world-cache write into the time spent waiting
// for the store mutex, waiting for SQLite's write lock, writing rows, and
// committing.
type worldWritePhases struct {
	start, locked, firstWrite, written time.Time
}

// worldWriteSlow is the total above which a world-cache read or write
// reports its phases.
const worldWriteSlow = time.Second

// worldCacheWaitWarn is the lock wait that makes a slow world-cache call a
// warning. Reading or writing a few hundred thousand rows takes a second or
// two by itself (564k rows read in 1.4-1.7 s at boot); that is reported at
// INFO. Time spent waiting for this store's mutex or SQLite's write lock is
// contention, and that is the warning.
const worldCacheWaitWarn = 500 * time.Millisecond

// reportWorldCacheTiming logs a slow world-cache call: a warning when wait,
// the time spent on locks, is contention, else an INFO line.
func reportWorldCacheTiming(wait time.Duration, format string, args ...any) {
	if wait >= worldCacheWaitWarn {
		logging.StoreWarn(format, args...)
		return
	}
	logging.Store(format, args...)
}

func (p worldWritePhases) log(files, rows int) {
	done := time.Now()
	total := done.Sub(p.start)
	if total < worldWriteSlow {
		return
	}
	reportWorldCacheTiming(p.locked.Sub(p.start)+p.firstWrite.Sub(p.locked), "world cache write: %d files, %d rows in %v (store lock wait %v, sqlite write lock %v, rows %v, commit %v)",
		files, rows, total.Round(time.Millisecond),
		p.locked.Sub(p.start).Round(time.Millisecond),
		p.firstWrite.Sub(p.locked).Round(time.Millisecond),
		p.written.Sub(p.firstWrite).Round(time.Millisecond),
		done.Sub(p.written).Round(time.Millisecond))
}

// DeleteWorldFiles removes world_files and all cached facts for multiple files.
func (s *LocalStore) DeleteWorldFiles(paths []string) error {
	return s.DeleteWorldFilesPreservingDeepPublications(paths, nil)
}

// DeleteWorldFilesPreservingDeepPublications removes file caches while leaving
// selected recovery journals available until the live retractions succeed.
func (s *LocalStore) DeleteWorldFilesPreservingDeepPublications(paths []string, preserve map[string]string) error {
	if len(paths) == 0 {
		return nil
	}

	timer := logging.StartTimer(logging.CategoryStore, "DeleteWorldFiles")
	defer timer.Stop()

	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	factStmt, err := tx.Prepare("DELETE FROM world_facts WHERE path = ? AND (NOT ? OR depth != ?)")
	if err != nil {
		return err
	}
	defer factStmt.Close()

	fileStmt, err := tx.Prepare("DELETE FROM world_files WHERE path = ?")
	if err != nil {
		return err
	}
	defer fileStmt.Close()

	for _, path := range paths {
		_, keepJournal := preserve[path]
		if _, err := factStmt.Exec(path, keepJournal, deepPublicationDepth); err != nil {
			return err
		}
		if _, err := fileStmt.Exec(path); err != nil {
			return err
		}
	}

	return tx.Commit()
}

// ListWorldFilePaths returns every cached world file path.
// Used by the incremental scanner to retire rows written by
// pre-canonicalisation scanners (absolute or backslash-laden keys)
// that SkipWhenUnchanged would otherwise never touch.
func (s *LocalStore) ListWorldFilePaths() ([]string, error) {
	timer := logging.StartTimer(logging.CategoryStore, "ListWorldFilePaths")
	defer timer.Stop()

	s.mu.RLock()
	defer s.mu.RUnlock()

	rows, err := s.db.Query("SELECT path FROM world_files")
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			continue
		}
		out = append(out, p)
	}
	return out, rows.Err()
}
