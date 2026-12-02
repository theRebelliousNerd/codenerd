// Package store implements persistence for the Cortex framework.
// This file implements the LearningStore for Autopoiesis (§8.3).
// Each shard can learn from patterns and persist them for future sessions.
package store

import (
	"codenerd/internal/config"
	"codenerd/internal/embedding"
	"codenerd/internal/logging"
	"codenerd/internal/types"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Learning represents a persisted learning from Autopoiesis.
type Learning struct {
	ID               int64     `json:"id"`
	ShardType        string    `json:"shard_type"`     // "coder", "tester", "reviewer"
	FactPredicate    string    `json:"fact_predicate"` // e.g., "style_preference", "avoid_pattern"
	FactArgs         []any     `json:"fact_args"`      // Arguments to the predicate
	LearnedAt        time.Time `json:"learned_at"`
	SourceCampaign   string    `json:"source_campaign"` // Campaign that taught this
	Confidence       float64   `json:"confidence"`      // Can decay over time (0.0-1.0)
	SemanticHandle   string    `json:"semantic_handle,omitempty"`
	HandleVersion    int       `json:"handle_version,omitempty"`
	HandleHash       string    `json:"handle_hash,omitempty"`
	Embedding        []byte    `json:"embedding,omitempty"`
	EmbeddingModelID string    `json:"embedding_model_id,omitempty"`
	EmbeddingDim     int       `json:"embedding_dim,omitempty"`
	EmbeddingTask    string    `json:"embedding_task,omitempty"`
}

// LearningStore manages shard learnings persistence per Cortex §8.3 Autopoiesis.
// Learnings are stored in SQLite files per shard type under .nerd/shards/.
type LearningStore struct {
	mu              sync.RWMutex
	basePath        string
	dbs             map[string]*sql.DB // One DB per shard type
	embeddingEngine embedding.EmbeddingEngine
	workerStop      chan struct{}
	workerDone      chan struct{}
	closed          bool // Close is terminal: nothing reopens a database after it
}

// learningShardName is what a shard type may be, since it names a file under
// the learnings directory: a letter or digit, then letters, digits, "_" or
// "-". No dot, separator, colon or space, so "../escape" or "C:\x" cannot
// leave the directory. The name is folded to lower case for its file and its
// handle: agents are named "MangleExpert", and on a case-insensitive
// filesystem "MangleExpert" and "mangleexpert" are one file, so they must be
// one database, not two handles on it.
var learningShardName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

// NewLearningStore creates a new learning store at the specified base path.
// Default path is ".nerd/shards" in the working directory.
func NewLearningStore(basePath string) (*LearningStore, error) {
	if basePath == "" {
		workspace, err := config.FindWorkspaceRoot()
		if err != nil {
			workspace = "."
		}
		basePath = filepath.Join(workspace, ".nerd", "shards")
	}
	// Absolute and clean, so a shard's file can be checked to sit directly in it.
	absBasePath, err := filepath.Abs(basePath)
	if err != nil {
		return nil, fmt.Errorf("resolve learnings directory: %w", err)
	}
	basePath = filepath.Clean(absBasePath)

	logging.Store("Initializing LearningStore at path: %s", basePath)

	// Ensure directory exists
	if err := os.MkdirAll(basePath, 0755); err != nil {
		logging.Get(logging.CategoryStore).Error("Failed to create learnings directory %s: %v", basePath, err)
		return nil, fmt.Errorf("failed to create learnings directory: %w", err)
	}

	logging.Store("LearningStore initialized for Autopoiesis persistence")
	return &LearningStore{
		basePath: basePath,
		dbs:      make(map[string]*sql.DB),
	}, nil
}

// shardDB resolves a shard type to its database handle key and file, refusing
// a name that could leave the learnings directory.
//
// Until 2026-09-26 the path was filepath.Join(basePath, shardType+
// "_learnings.db") unchecked, so a shard type of "../escape" -- and shard
// types reach Save from Dream consultations, which a model shapes -- wrote a
// database outside the directory. The fix was written in July and stashed,
// never landed.
func (ls *LearningStore) shardDB(shardType string) (key, path string, err error) {
	if !learningShardName.MatchString(shardType) {
		return "", "", fmt.Errorf("invalid shard type %q: want a letter or digit, then letters, digits, '_' or '-' (at most 64)", shardType)
	}
	key = strings.ToLower(shardType)
	path = filepath.Join(ls.basePath, key+"_learnings.db")
	if filepath.Dir(path) != ls.basePath {
		return "", "", fmt.Errorf("learning database for %q escaped %s", shardType, ls.basePath)
	}
	return key, path, nil
}

// getDB returns the database connection for a shard type, creating it if needed.
func (ls *LearningStore) getDB(shardType string) (*sql.DB, error) {
	return ls.openShardDB(shardType, true)
}

var errLearningShardAbsent = errors.New("learning shard has no database")

// readShardDB returns a nil database for a shard with no file.
func (ls *LearningStore) readShardDB(shardType string) (*sql.DB, error) {
	db, err := ls.getExistingDB(shardType)
	if errors.Is(err, errLearningShardAbsent) {
		return nil, nil
	}
	return db, err
}

// getExistingDB opens a discovered shard without creating a missing file.
// Existing stores can still receive schema upgrades.
func (ls *LearningStore) getExistingDB(shardType string) (*sql.DB, error) {
	return ls.openShardDB(shardType, false)
}

func (ls *LearningStore) openShardDB(shardType string, create bool) (*sql.DB, error) {
	key, dbPath, err := ls.shardDB(shardType)
	if err != nil {
		return nil, err
	}
	ls.mu.Lock()
	defer ls.mu.Unlock()

	if ls.closed {
		return nil, fmt.Errorf("learning store is closed")
	}
	if db, ok := ls.dbs[key]; ok {
		return db, nil
	}

	if !create {
		// Lstat distinguishes a missing file from a dangling link. Verify
		// the storage directory separately so its loss is still an error.
		if _, err := os.Lstat(dbPath); err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				return nil, fmt.Errorf("inspect learning database for %s: %w", shardType, err)
			}
			dir, err := os.Stat(ls.basePath)
			if err != nil {
				return nil, fmt.Errorf("inspect learnings directory: %w", err)
			}
			if !dir.IsDir() {
				return nil, fmt.Errorf("learnings path is not a directory: %s", ls.basePath)
			}
			return nil, fmt.Errorf("%w for shard %s", errLearningShardAbsent, shardType)
		}
	}

	logging.StoreDebug("Opening learning database for shard=%s at %s", shardType, dbPath)

	path := filepath.ToSlash(dbPath)
	if !strings.HasPrefix(path, "/") {
		path = "/" + path // Windows drive path
	}
	mode := "mode=rw"
	if create {
		mode = "mode=rwc"
	}
	uri := url.URL{Scheme: "file", Path: path, RawQuery: mode}
	db, err := sql.Open("sqlite3", uri.String())
	if err != nil {
		logging.Get(logging.CategoryStore).Error("Failed to open learnings db for %s: %v", shardType, err)
		return nil, fmt.Errorf("failed to open learnings db: %w", err)
	}
	ApplyDefaultPragmas(db, ProfileHot)

	// Initialize schema
	if err := ls.initializeSchema(db); err != nil {
		logging.Get(logging.CategoryStore).Error("Failed to initialize learning schema for %s: %v", shardType, err)
		db.Close()
		return nil, err
	}
	if err := RunMigrations(db); err != nil {
		logging.Get(logging.CategoryStore).Error("LearningStore migrations failed for %s: %v", shardType, err)
		if closeErr := db.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close failed learning database for %s: %w", shardType, closeErr))
		}
		return nil, fmt.Errorf("failed to migrate learning database for %s: %w", shardType, err)
	}
	if err := ls.ensureLearningIndexes(db); err != nil {
		logging.Get(logging.CategoryStore).Warn("LearningStore index ensure failed for %s: %v", shardType, err)
	}

	ls.dbs[key] = db
	logging.StoreDebug("Learning database ready for shard=%s", shardType)
	return db, nil
}

// initializeSchema creates the learnings table.
func (ls *LearningStore) initializeSchema(db *sql.DB) error {
	schema := `
	CREATE TABLE IF NOT EXISTS learnings (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		shard_type TEXT NOT NULL,
		fact_predicate TEXT NOT NULL,
		fact_args TEXT NOT NULL,
		learned_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
		source_campaign TEXT DEFAULT '',
		confidence REAL DEFAULT 1.0,
		semantic_handle TEXT,
		handle_version INTEGER DEFAULT 0,
		handle_hash TEXT,
		embedding BLOB,
		embedding_model_id TEXT,
		embedding_dim INTEGER,
		embedding_task TEXT,
		UNIQUE(fact_predicate, fact_args)
	);
	CREATE INDEX IF NOT EXISTS idx_learnings_predicate ON learnings(fact_predicate);
	CREATE INDEX IF NOT EXISTS idx_learnings_confidence ON learnings(confidence);
	`
	_, err := db.Exec(schema)
	return err
}

// Save persists a learning to the store.
func (ls *LearningStore) Save(shardType string, factPredicate string, factArgs []any, sourceCampaign string) error {
	timer := logging.StartTimer(logging.CategoryStore, "LearningStore.Save")
	defer timer.Stop()

	db, err := ls.getDB(shardType)
	if err != nil {
		return err
	}

	logging.StoreDebug("Saving learning: shard=%s predicate=%s campaign=%s", shardType, factPredicate, sourceCampaign)

	argsJSON, err := json.Marshal(factArgs)
	if err != nil {
		logging.Get(logging.CategoryStore).Error("Failed to marshal fact args: %v", err)
		return fmt.Errorf("failed to marshal fact args: %w", err)
	}

	// Build lexical handle immediately so fresh-process JIT recall works
	// without waiting for the embedding worker. Reuses the canonical
	// reflection helper so Save and the worker agree on handle text.
	handle := buildLearningHandle(shardType, factPredicate, factArgs)
	handleVersion := 0
	handleHash := ""
	if handle != "" {
		handleVersion = learningHandleVersion
		handleHash = computeDescriptorHash(handle)
	}

	// Reinforcement preserves existing descriptor and embedding identity. Legacy
	// missing handles remain readable through the lexical fallback; the reflection
	// worker owns migration and re-embedding of older descriptors.
	_, err = db.Exec(`
		INSERT INTO learnings (shard_type, fact_predicate, fact_args, source_campaign, confidence, semantic_handle, handle_version, handle_hash)
		VALUES (?, ?, ?, ?, 1.0, ?, ?, ?)
		ON CONFLICT(fact_predicate, fact_args) DO UPDATE SET
			confidence = MIN(1.0, confidence + 0.1),
			learned_at = CURRENT_TIMESTAMP,
			source_campaign = excluded.source_campaign
	`, shardType, factPredicate, string(argsJSON), sourceCampaign, handle, handleVersion, handleHash)

	if err != nil {
		logging.Get(logging.CategoryStore).Error("Failed to save learning %s: %v", factPredicate, err)
		return err
	}

	logging.StoreDebug("Learning saved/reinforced: %s for shard=%s", factPredicate, shardType)
	return nil
}

// SaveBatch persists multiple learnings to the store efficiently using a single transaction.
func (ls *LearningStore) SaveBatch(shardType string, learnings []types.ShardLearning, sourceCampaign string) error {
	timer := logging.StartTimer(logging.CategoryStore, "LearningStore.SaveBatch")
	defer timer.Stop()

	if len(learnings) == 0 {
		return nil
	}

	db, err := ls.getDB(shardType)
	if err != nil {
		return err
	}

	logging.StoreDebug("Saving batch of %d learnings for shard=%s campaign=%s", len(learnings), shardType, sourceCampaign)

	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("failed to begin transaction: %w", err)
	}
	defer tx.Rollback()

	stmt, err := tx.Prepare(`
		INSERT INTO learnings (shard_type, fact_predicate, fact_args, source_campaign, confidence, semantic_handle, handle_version, handle_hash)
		VALUES (?, ?, ?, ?, 1.0, ?, ?, ?)
		ON CONFLICT(fact_predicate, fact_args) DO UPDATE SET
			confidence = MIN(1.0, confidence + 0.1),
			learned_at = CURRENT_TIMESTAMP,
			source_campaign = excluded.source_campaign
	`)
	if err != nil {
		return fmt.Errorf("failed to prepare statement: %w", err)
	}
	defer stmt.Close()

	for _, learning := range learnings {
		argsJSON, err := json.Marshal(learning.FactArgs)
		if err != nil {
			logging.Get(logging.CategoryStore).Error("Failed to marshal fact args for batch save: %v", err)
			return fmt.Errorf("failed to marshal fact args: %w", err)
		}

		// Build lexical handle immediately so fresh-process recall works without embedding.
		handle := buildLearningHandle(shardType, learning.FactPredicate, learning.FactArgs)
		handleVersion := 0
		handleHash := ""
		if handle != "" {
			handleVersion = learningHandleVersion
			handleHash = computeDescriptorHash(handle)
		}

		_, err = stmt.Exec(shardType, learning.FactPredicate, string(argsJSON), sourceCampaign, handle, handleVersion, handleHash)
		if err != nil {
			logging.Get(logging.CategoryStore).Error("Failed to save learning in batch %s: %v", learning.FactPredicate, err)
			return err
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("failed to commit learning batch: %w", err)
	}

	logging.StoreDebug("Successfully saved batch of %d learnings for shard=%s", len(learnings), shardType)
	return nil
}

// decodeLearningArgs decodes a stored fact_args payload with exact numeric
// fidelity: integer literals come back as int64, decimals as float64. Plain
// json.Unmarshal decodes every number as float64, which corrupts int64s past
// 2^53 AND breaks handle convergence — Save builds the lexical handle from
// the caller's args while the reflection worker rebuilds it from decoded
// args, so a numeric learning would hash differently at each site and
// re-embed forever. Legacy rows decode identically; only number types change.
func decodeLearningArgs(argsJSON string) ([]any, error) {
	if argsJSON == "" {
		return nil, nil
	}
	dec := json.NewDecoder(strings.NewReader(argsJSON))
	dec.UseNumber()
	var raw []any
	if err := dec.Decode(&raw); err != nil {
		return nil, err
	}
	return normalizeJSONNumbers(raw).([]any), nil
}

// normalizeJSONNumbers walks decoded JSON, restoring numbers to int64 when
// the literal is an exact integer and float64 otherwise. Unparseable literals
// keep their json.Number so display and re-marshal stay stable.
func normalizeJSONNumbers(v any) any {
	switch t := v.(type) {
	case json.Number:
		if i, err := t.Int64(); err == nil {
			return i
		}
		if f, err := t.Float64(); err == nil {
			return f
		}
		return t
	case map[string]any:
		for k, e := range t {
			t[k] = normalizeJSONNumbers(e)
		}
		return t
	case []any:
		for i, e := range t {
			t[i] = normalizeJSONNumbers(e)
		}
		return t
	default:
		return v
	}
}

// Load retrieves all learnings for a shard type.
func (ls *LearningStore) Load(shardType string) ([]types.ShardLearning, error) {
	timer := logging.StartTimer(logging.CategoryStore, "LearningStore.Load")
	defer timer.Stop()

	db, err := ls.readShardDB(shardType)
	if err != nil || db == nil {
		return nil, err
	}

	logging.StoreDebug("Loading learnings for shard=%s (confidence > 0.3)", shardType)

	rows, err := db.Query(`
		SELECT id, shard_type, fact_predicate, fact_args, learned_at, source_campaign, confidence
		FROM learnings
		WHERE confidence > 0.3
		ORDER BY confidence DESC, learned_at DESC
	`)
	if err != nil {
		logging.Get(logging.CategoryStore).Error("Failed to load learnings for %s: %v", shardType, err)
		return nil, err
	}
	defer rows.Close()

	var learnings []types.ShardLearning
	for rows.Next() {
		var l Learning
		var argsJSON string
		if err := rows.Scan(&l.ID, &l.ShardType, &l.FactPredicate, &argsJSON, &l.LearnedAt, &l.SourceCampaign, &l.Confidence); err != nil {
			continue
		}
		factArgs, err := decodeLearningArgs(argsJSON)
		if err != nil {
			continue
		}
		learnings = append(learnings, types.ShardLearning{
			FactPredicate: l.FactPredicate,
			FactArgs:      factArgs,
			Confidence:    l.Confidence,
			Timestamp:     l.LearnedAt.Unix(),
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate learnings for shard %s: %w", shardType, err)
	}

	logging.StoreDebug("Loaded %d learnings for shard=%s", len(learnings), shardType)
	return learnings, nil
}

// LoadByPredicate retrieves learnings filtered by predicate.
func (ls *LearningStore) LoadByPredicate(shardType, predicate string) ([]types.ShardLearning, error) {
	timer := logging.StartTimer(logging.CategoryStore, "LearningStore.LoadByPredicate")
	defer timer.Stop()

	db, err := ls.readShardDB(shardType)
	if err != nil || db == nil {
		return nil, err
	}

	logging.StoreDebug("Loading learnings by predicate: shard=%s predicate=%s", shardType, predicate)

	rows, err := db.Query(`
		SELECT id, shard_type, fact_predicate, fact_args, learned_at, source_campaign, confidence
		FROM learnings
		WHERE fact_predicate = ? AND confidence > 0.3
		ORDER BY confidence DESC
	`, predicate)
	if err != nil {
		logging.Get(logging.CategoryStore).Error("Failed to load learnings by predicate: %v", err)
		return nil, err
	}
	defer rows.Close()

	var learnings []types.ShardLearning
	for rows.Next() {
		var l Learning
		var argsJSON string
		if err := rows.Scan(&l.ID, &l.ShardType, &l.FactPredicate, &argsJSON, &l.LearnedAt, &l.SourceCampaign, &l.Confidence); err != nil {
			continue
		}
		factArgs, err := decodeLearningArgs(argsJSON)
		if err != nil {
			continue
		}
		learnings = append(learnings, types.ShardLearning{
			FactPredicate: l.FactPredicate,
			FactArgs:      factArgs,
			Confidence:    l.Confidence,
			Timestamp:     l.LearnedAt.Unix(),
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate learnings for predicate %s: %w", predicate, err)
	}

	logging.StoreDebug("Loaded %d learnings for predicate=%s", len(learnings), predicate)
	return learnings, nil
}

// DecayConfidence reduces confidence of old learnings over time.
// This implements "forgetting" - learnings not reinforced will fade.
func (ls *LearningStore) DecayConfidence(shardType string, decayFactor float64) error {
	timer := logging.StartTimer(logging.CategoryStore, "LearningStore.DecayConfidence")
	defer timer.Stop()

	db, err := ls.getDB(shardType)
	if err != nil {
		return err
	}

	logging.Store("Decaying confidence for shard=%s (factor=%.2f)", shardType, decayFactor)

	// Decay learnings older than 7 days that haven't been reinforced
	result, err := db.Exec(`
		UPDATE learnings
		SET confidence = confidence * ?
		WHERE learned_at < datetime('now', '-7 days')
	`, decayFactor)
	if err != nil {
		logging.Get(logging.CategoryStore).Error("Failed to decay confidence: %v", err)
		return err
	}

	decayedRows, _ := result.RowsAffected()
	logging.StoreDebug("Decayed confidence on %d learnings", decayedRows)

	// Clean up very low confidence learnings
	result, err = db.Exec(`DELETE FROM learnings WHERE confidence < 0.1`)
	if err != nil {
		logging.Get(logging.CategoryStore).Error("Failed to cleanup low-confidence learnings: %v", err)
		return err
	}

	deletedRows, _ := result.RowsAffected()
	if deletedRows > 0 {
		logging.Store("Pruned %d forgotten learnings (confidence < 0.1) for shard=%s", deletedRows, shardType)
	}

	return nil
}

// Delete removes a specific learning.
func (ls *LearningStore) Delete(shardType string, factPredicate string, factArgs []any) error {
	db, err := ls.getDB(shardType)
	if err != nil {
		return err
	}

	logging.StoreDebug("Deleting learning: shard=%s predicate=%s", shardType, factPredicate)

	// Both write paths check this error; only the delete used to drop it, and
	// dropping it is worse here than on a write. A failed marshal yields "",
	// so the statement becomes `fact_args = ''` -- a value no write ever
	// stores, so it matches nothing, deletes nothing, and returns nil. The
	// caller is told the learning was retracted while the kernel still holds
	// it, which for a system that derives from facts is a wrong answer with no
	// symptom.
	argsJSON, err := json.Marshal(factArgs)
	if err != nil {
		logging.Get(logging.CategoryStore).Error("Cannot delete learning %s: fact args are not JSON-serializable: %v", factPredicate, err)
		return fmt.Errorf("delete learning %s: fact args are not JSON-serializable: %w", factPredicate, err)
	}

	_, err = db.Exec(`DELETE FROM learnings WHERE fact_predicate = ? AND fact_args = ?`,
		factPredicate, string(argsJSON))
	if err != nil {
		logging.Get(logging.CategoryStore).Error("Failed to delete learning %s: %v", factPredicate, err)
		return err
	}

	logging.StoreDebug("Learning deleted: %s for shard=%s", factPredicate, shardType)
	return nil
}

// GetStats returns statistics about stored learnings.
func (ls *LearningStore) GetStats(shardType string) (map[string]any, error) {
	timer := logging.StartTimer(logging.CategoryStore, "LearningStore.GetStats")
	defer timer.Stop()

	db, err := ls.readShardDB(shardType)
	if err != nil {
		return nil, err
	}

	predicateCounts := make(map[string]int64)
	stats := map[string]any{
		"total_learnings": int64(0),
		"avg_confidence":  float64(0),
		"by_predicate":    predicateCounts,
	}
	if db == nil {
		return stats, nil
	}

	logging.StoreDebug("Computing learning statistics for shard=%s", shardType)

	// Every Scan and the Query below used to be unchecked. A shard whose
	// learnings table was missing, locked or schema-drifted reported
	// total_learnings 0, avg_confidence 0 and an empty by_predicate map — the
	// exact numbers a healthy shard that has learned nothing reports. "The agent
	// has learned nothing yet" and "the learning store is broken" are opposite
	// conclusions and this function could not tell them apart.
	var total int64
	if err := db.QueryRow(`SELECT COUNT(*) FROM learnings`).Scan(&total); err != nil {
		return nil, fmt.Errorf("count learnings for shard %s: %w", shardType, err)
	}
	stats["total_learnings"] = total

	// AVG over an empty table is NULL, which is not an error — it is the honest
	// answer for a shard with no learnings, so it scans through NullFloat64 and
	// reports 0 with total_learnings 0 alongside it to say why.
	var avgConfidence sql.NullFloat64
	if err := db.QueryRow(`SELECT AVG(confidence) FROM learnings`).Scan(&avgConfidence); err != nil {
		return nil, fmt.Errorf("average learning confidence for shard %s: %w", shardType, err)
	}
	stats["avg_confidence"] = avgConfidence.Float64

	// Count by predicate
	rows, err := db.Query(`SELECT fact_predicate, COUNT(*) FROM learnings GROUP BY fact_predicate`)
	if err != nil {
		return nil, fmt.Errorf("group learnings by predicate for shard %s: %w", shardType, err)
	}
	defer rows.Close()
	for rows.Next() {
		var pred string
		var count int64
		if err := rows.Scan(&pred, &count); err != nil {
			return nil, fmt.Errorf("scan learning predicate counts for shard %s: %w", shardType, err)
		}
		predicateCounts[pred] = count
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate learning predicate counts for shard %s: %w", shardType, err)
	}

	logging.StoreDebug("Learning stats for shard=%s: total=%d, avg_confidence=%.2f", shardType, total, avgConfidence.Float64)
	return stats, nil
}

// Close closes all database connections.
func (ls *LearningStore) Close() error {
	ls.stopLearningReflectionWorker()
	ls.mu.Lock()
	defer ls.mu.Unlock()

	logging.Store("Closing LearningStore (closing %d database connections)", len(ls.dbs))

	for shardType, db := range ls.dbs {
		logging.StoreDebug("Closing learning database for shard=%s", shardType)
		db.Close()
	}
	ls.dbs = make(map[string]*sql.DB)
	// Terminal: a Save after Close used to reopen a database no one would
	// close again.
	ls.closed = true
	return nil
}
