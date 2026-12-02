package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"codenerd/internal/logging"
	"codenerd/internal/types"
)

// knowledgeEmbeddingFailures counts knowledge atoms stored without a vector
// because embedding them failed, across every LocalStore in this process
// (the project store and each agent KB are separate stores over one engine).
var knowledgeEmbeddingFailures atomic.Int64

// KnowledgeEmbeddingFailures returns the count above. An operation that
// stores knowledge in bulk (init) diffs it around its run and reports atoms
// that were stored unsearchable instead of only logging each one.
func KnowledgeEmbeddingFailures() int64 {
	return knowledgeEmbeddingFailures.Load()
}

// =============================================================================
// KNOWLEDGE ATOMS
// =============================================================================

// KnowledgeAtom represents a piece of knowledge stored for agents.
type KnowledgeAtom struct {
	ID         int64
	Concept    string
	Content    string
	Source     string
	Confidence float64
	Tags       []string
	CreatedAt  time.Time
}

// deriveKnowledgeAtomTags builds a deterministic non-empty tag slice from a
// knowledge atom's concept and source provenance so knowledge_atoms.tags and
// KnowledgeAtom.Tags are populated across both SQLite and vector storage.
func deriveKnowledgeAtomTags(concept, source string) []string {
	seen := make(map[string]bool, 4)
	var tags []string
	add := func(raw string) {
		t := strings.ToLower(strings.TrimSpace(raw))
		if t == "" || seen[t] {
			return
		}
		seen[t] = true
		tags = append(tags, t)
	}
	for _, part := range strings.FieldsFunc(source, func(r rune) bool {
		return r == '/' || r == ':' || r == '@'
	}) {
		add(part)
	}
	for _, part := range strings.FieldsFunc(concept, func(r rune) bool {
		return r == '/' || r == ':' || r == '@'
	}) {
		add(part)
	}
	if len(tags) == 0 {
		tags = []string{"knowledge"}
	}
	return tags
}

func encodeKnowledgeAtomTags(tags []string) string {
	if len(tags) == 0 {
		tags = []string{"knowledge"}
	}
	data, err := json.Marshal(tags)
	if err != nil {
		return `["knowledge"]`
	}
	return string(data)
}

func decodeKnowledgeAtomTags(raw, concept, source string) []string {
	trimmed := strings.TrimSpace(raw)
	if trimmed != "" && trimmed != "[]" && trimmed != "null" {
		var parsed []string
		if err := json.Unmarshal([]byte(trimmed), &parsed); err == nil && len(parsed) > 0 {
			return parsed
		}
	}
	return deriveKnowledgeAtomTags(concept, source)
}

// StoreKnowledgeAtom stores a knowledge atom for agent knowledge bases.
// This is used by Type 3 agents to persist their expertise. source names the
// producer that learned it ("init/research", "chat/ingest", ...): the row's
// source column, which no writer filled until the knowledge-fill gate
// (internal/kbfill) named it.
func (s *LocalStore) StoreKnowledgeAtom(concept, content string, confidence float64, source string) error {
	timer := logging.StartTimer(logging.CategoryStore, "StoreKnowledgeAtom")
	defer timer.Stop()

	s.mu.Lock()
	defer s.mu.Unlock()

	logging.StoreDebug("Storing knowledge atom: concept=%s content_len=%d confidence=%.2f", concept, len(content), confidence)

	_, err := insertKnowledgeAtom(s.db.Exec, KnowledgeAtom{Concept: concept, Content: content, Confidence: confidence, Source: source})
	if err != nil {
		logging.Get(logging.CategoryStore).Error("Failed to store knowledge atom %s: %v", concept, err)
		return err
	}

	logging.StoreDebug("Knowledge atom stored: concept=%s", concept)
	return nil
}

func insertKnowledgeAtom(exec func(string, ...any) (sql.Result, error), atom KnowledgeAtom) (int64, error) {
	hash := ComputeContentHash(atom.Concept, atom.Content)
	tags := encodeKnowledgeAtomTags(deriveKnowledgeAtomTags(atom.Concept, atom.Source))
	result, err := exec(`INSERT INTO knowledge_atoms (concept, content, confidence, content_hash, source, tags) VALUES (?, ?, ?, ?, ?, ?)`,
		atom.Concept, atom.Content, atom.Confidence, hash, atom.Source, tags)
	if err != nil && strings.Contains(strings.ToLower(err.Error()), "no column named tags") {
		result, err = exec(`INSERT INTO knowledge_atoms (concept, content, confidence, content_hash, source) VALUES (?, ?, ?, ?, ?)`,
			atom.Concept, atom.Content, atom.Confidence, hash, atom.Source)
	}
	if err != nil {
		return 0, err
	}
	return result.LastInsertId()
}

// ensureContentHashes backfills content_hash for any existing atoms that are missing it.
// This is called automatically on DB open to handle atoms created before the content_hash column was added.
func (s *LocalStore) ensureContentHashes() error {
	timer := logging.StartTimer(logging.CategoryStore, "ensureContentHashes")
	defer timer.Stop()

	// Check if knowledge_atoms table exists
	var tableExists int
	if err := s.db.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='knowledge_atoms'").Scan(&tableExists); err != nil || tableExists == 0 {
		logging.StoreDebug("knowledge_atoms table does not exist, skipping backfill")
		return nil
	}

	// Check if content_hash column exists. NOTE: do NOT use defer
	// rows.Close() here — go-sqlite3 holds the underlying connection
	// until rows.Close returns, and the QueryRow below would block
	// waiting for that connection (caused a 9-minute deadlock in
	// TestPersistFastSnapshotToDB_PreservesGlobalFacts before this was
	// reverted). Close explicitly before the next query.
	rows, err := s.db.Query("PRAGMA table_info(knowledge_atoms)")
	if err != nil {
		return fmt.Errorf("failed to get table info: %w", err)
	}
	hasContentHash := false
	hasTags := false
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull, pk int
		var dfltValue any
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dfltValue, &pk); err != nil {
			continue
		}
		if name == "content_hash" {
			hasContentHash = true
		}
		if name == "tags" {
			hasTags = true
		}
	}
	if err := rows.Close(); err != nil {
		logging.Get(logging.CategoryStore).Warn("ensureContentHashes: rows.Close() failed: %v", err)
	}

	if hasTags {
		if err := s.backfillKnowledgeAtomTags(); err != nil {
			logging.Get(logging.CategoryStore).Warn("ensureContentHashes: backfillKnowledgeAtomTags failed: %v", err)
		}
	}

	if !hasContentHash {
		logging.StoreDebug("content_hash column does not exist, skipping backfill")
		return nil
	}

	// Count atoms missing content_hash
	var missingCount int
	if err := s.db.QueryRow("SELECT COUNT(*) FROM knowledge_atoms WHERE content_hash IS NULL OR content_hash = ''").Scan(&missingCount); err != nil {
		return fmt.Errorf("failed to count missing hashes: %w", err)
	}

	if missingCount == 0 {
		logging.StoreDebug("All atoms have content_hash, no backfill needed")
		return nil
	}

	logging.Store("Backfilling content_hash for %d atoms", missingCount)

	// Fetch and update atoms missing content_hash
	atomRows, err := s.db.Query("SELECT id, concept, content FROM knowledge_atoms WHERE content_hash IS NULL OR content_hash = ''")
	if err != nil {
		return fmt.Errorf("failed to query atoms for backfill: %w", err)
	}
	defer atomRows.Close()

	type pendingUpdate struct {
		id   int64
		hash string
	}
	var pending []pendingUpdate
	for atomRows.Next() {
		var id int64
		var concept, content string
		if err := atomRows.Scan(&id, &concept, &content); err != nil {
			continue
		}
		pending = append(pending, pendingUpdate{
			id:   id,
			hash: ComputeContentHash(concept, content),
		})
	}
	// Close the read cursor before writing to avoid SQLITE_BUSY/locked errors.
	atomRows.Close()

	updated := 0
	if len(pending) > 0 {
		tx, txErr := s.db.Begin()
		if txErr != nil {
			return fmt.Errorf("failed to begin backfill transaction: %w", txErr)
		}
		stmt, prepErr := tx.Prepare("UPDATE knowledge_atoms SET content_hash = ? WHERE id = ?")
		if prepErr != nil {
			tx.Rollback()
			return fmt.Errorf("failed to prepare backfill update: %w", prepErr)
		}
		for _, u := range pending {
			if _, err := stmt.Exec(u.hash, u.id); err != nil {
				logging.Get(logging.CategoryStore).Warn("Failed to update hash for atom %d: %v", u.id, err)
				continue
			}
			updated++
		}
		stmt.Close()
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("failed to commit backfill: %w", err)
		}
	}

	logging.Store("Backfilled content_hash for %d/%d atoms", updated, missingCount)
	return nil
}

func (s *LocalStore) backfillKnowledgeAtomTags() error {
	var missing int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM knowledge_atoms WHERE tags IS NULL OR trim(tags) IN ('', '[]', 'null')`).Scan(&missing); err != nil || missing == 0 {
		return err
	}
	rows, err := s.db.Query(`SELECT id, COALESCE(concept, ''), COALESCE(source, '') FROM knowledge_atoms WHERE tags IS NULL OR trim(tags) IN ('', '[]', 'null')`)
	if err != nil {
		return err
	}
	type pendingTag struct {
		id   int64
		tags string
	}
	var pending []pendingTag
	for rows.Next() {
		var id int64
		var concept, source string
		if err := rows.Scan(&id, &concept, &source); err != nil {
			continue
		}
		pending = append(pending, pendingTag{
			id:   id,
			tags: encodeKnowledgeAtomTags(deriveKnowledgeAtomTags(concept, source)),
		})
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if len(pending) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	stmt, err := tx.Prepare(`UPDATE knowledge_atoms SET tags = ? WHERE id = ?`)
	if err != nil {
		_ = tx.Rollback()
		return err
	}
	for _, p := range pending {
		_, _ = stmt.Exec(p.tags, p.id)
	}
	_ = stmt.Close()
	return tx.Commit()
}

// GetKnowledgeAtoms retrieves knowledge atoms by concept.
func (s *LocalStore) GetKnowledgeAtoms(concept string) ([]KnowledgeAtom, error) {
	timer := logging.StartTimer(logging.CategoryStore, "GetKnowledgeAtoms")
	defer timer.Stop()

	s.mu.RLock()
	defer s.mu.RUnlock()

	logging.StoreDebug("Retrieving knowledge atoms: concept=%s", concept)

	rows, err := s.db.Query(
		`SELECT id, concept, content, confidence, COALESCE(source, ''), COALESCE(tags, '[]'), created_at FROM knowledge_atoms WHERE concept = ?`,
		concept,
	)
	if err != nil {
		logging.Get(logging.CategoryStore).Error("Failed to query knowledge atoms for %s: %v", concept, err)
		return nil, err
	}
	defer rows.Close()

	var atoms []KnowledgeAtom
	for rows.Next() {
		var atom KnowledgeAtom
		var rawTags string
		if err := rows.Scan(&atom.ID, &atom.Concept, &atom.Content, &atom.Confidence, &atom.Source, &rawTags, &atom.CreatedAt); err != nil {
			continue
		}
		atom.Tags = decodeKnowledgeAtomTags(rawTags, atom.Concept, atom.Source)
		atoms = append(atoms, atom)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	logging.StoreDebug("Retrieved %d knowledge atoms for concept=%s", len(atoms), concept)
	return atoms, nil
}

// GetAllKnowledgeAtoms retrieves all knowledge atoms.
func (s *LocalStore) GetAllKnowledgeAtoms() ([]KnowledgeAtom, error) {
	timer := logging.StartTimer(logging.CategoryStore, "GetAllKnowledgeAtoms")
	defer timer.Stop()

	s.mu.RLock()
	defer s.mu.RUnlock()

	logging.StoreDebug("Retrieving all knowledge atoms")

	rows, err := s.db.Query(`SELECT id, concept, content, confidence, COALESCE(source, ''), COALESCE(tags, '[]'), created_at FROM knowledge_atoms ORDER BY created_at DESC`)
	if err != nil {
		logging.Get(logging.CategoryStore).Error("Failed to query all knowledge atoms: %v", err)
		return nil, err
	}
	defer rows.Close()

	var atoms []KnowledgeAtom
	for rows.Next() {
		var atom KnowledgeAtom
		var rawTags string
		if err := rows.Scan(&atom.ID, &atom.Concept, &atom.Content, &atom.Confidence, &atom.Source, &rawTags, &atom.CreatedAt); err != nil {
			continue
		}
		atom.Tags = decodeKnowledgeAtomTags(rawTags, atom.Concept, atom.Source)
		atoms = append(atoms, atom)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	logging.StoreDebug("Retrieved %d total knowledge atoms", len(atoms))
	return atoms, nil
}

// GetKnowledgeAtomsByPrefix retrieves knowledge atoms matching a concept prefix.
// Used for querying strategic knowledge (e.g., "strategic/%").
func (s *LocalStore) GetKnowledgeAtomsByPrefix(conceptPrefix string) ([]KnowledgeAtom, error) {
	timer := logging.StartTimer(logging.CategoryStore, "GetKnowledgeAtomsByPrefix")
	defer timer.Stop()

	s.mu.RLock()
	defer s.mu.RUnlock()

	logging.StoreDebug("Retrieving knowledge atoms with prefix: %s", conceptPrefix)

	// Use LIKE with % wildcard for prefix matching
	pattern := conceptPrefix + "%"
	rows, err := s.db.Query(
		`SELECT id, concept, content, confidence, COALESCE(source, ''), COALESCE(tags, '[]'), created_at FROM knowledge_atoms WHERE concept LIKE ? ORDER BY confidence DESC`,
		pattern,
	)
	if err != nil {
		// Table may not exist yet if no atoms have been stored
		if strings.Contains(err.Error(), "no such table") {
			logging.StoreDebug("knowledge_atoms table does not exist yet, returning empty")
			return nil, nil
		}
		logging.Get(logging.CategoryStore).Error("Failed to query knowledge atoms by prefix %s: %v", conceptPrefix, err)
		return nil, err
	}
	defer rows.Close()

	var atoms []KnowledgeAtom
	for rows.Next() {
		var atom KnowledgeAtom
		var rawTags string
		if err := rows.Scan(&atom.ID, &atom.Concept, &atom.Content, &atom.Confidence, &atom.Source, &rawTags, &atom.CreatedAt); err != nil {
			continue
		}
		atom.Tags = decodeKnowledgeAtomTags(rawTags, atom.Concept, atom.Source)
		atoms = append(atoms, atom)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	logging.StoreDebug("Retrieved %d knowledge atoms for prefix=%s", len(atoms), conceptPrefix)
	return atoms, nil
}

// RecentKnowledgeAtoms lists the newest knowledge atoms from the vectors table
// — the half of the dual store that the live semantic path actually reads.
//
// The two halves can and do diverge. In this workspace the knowledge_atoms
// table holds 0 rows in .nerd/knowledge.db while the vectors table holds 1,417,
// every one of them content_type=knowledge_atom, because the atoms written
// through StoreKnowledgeAtom (no embedding) land in per-shard databases while
// the embedded corpus lives in the main one. A lister that reads only
// knowledge_atoms therefore reports an empty knowledge base on a workspace
// whose semantic search answers every query.
func (s *LocalStore) RecentKnowledgeAtoms(limit int) ([]KnowledgeAtom, error) {
	timer := logging.StartTimer(logging.CategoryStore, "RecentKnowledgeAtoms")
	defer timer.Stop()

	if limit <= 0 {
		limit = 10
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	rows, err := s.db.Query(
		`SELECT content, metadata, created_at FROM vectors ORDER BY created_at DESC LIMIT ?`,
		limit*4, // over-fetch, then keep only knowledge atoms
	)
	if err != nil {
		if strings.Contains(err.Error(), "no such table") {
			return nil, nil
		}
		logging.Get(logging.CategoryStore).Error("Failed to list recent knowledge atoms: %v", err)
		return nil, err
	}
	defer rows.Close()

	var atoms []KnowledgeAtom
	for rows.Next() {
		var content string
		var metaJSON sql.NullString
		var createdAt time.Time
		if err := rows.Scan(&content, &metaJSON, &createdAt); err != nil {
			continue
		}

		meta := map[string]any{}
		if metaJSON.Valid && metaJSON.String != "" {
			_ = json.Unmarshal([]byte(metaJSON.String), &meta)
		}
		if !matchesMetadata(meta, "content_type", "knowledge_atom") {
			continue
		}

		atom := KnowledgeAtom{Content: content, CreatedAt: createdAt, Confidence: 0.8}
		if concept, ok := meta["concept"].(string); ok {
			atom.Concept = concept
		}
		if conf, ok := meta["confidence"].(float64); ok {
			atom.Confidence = conf
		}
		atoms = append(atoms, atom)

		if len(atoms) >= limit {
			break
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	logging.StoreDebug("Retrieved %d recent knowledge atoms from the vector store", len(atoms))
	return atoms, nil
}

// =============================================================================
// SEMANTIC KNOWLEDGE BRIDGE
// =============================================================================
// These methods enable semantic search over knowledge atoms by dual-storing
// them in both the knowledge_atoms table (for prefix queries) and the vectors
// table (for embedding-based semantic search).

// StoreKnowledgeAtomWithEmbedding stores a knowledge atom to BOTH the knowledge_atoms
// table AND the vectors table with embeddings for semantic search.
// This enables knowledge atoms to be:
// 1. Queried by exact concept prefix (via GetKnowledgeAtomsByPrefix)
// 2. Semantically searched (via SearchKnowledgeAtomsSemantic)
func (s *LocalStore) StoreKnowledgeAtomWithEmbedding(ctx context.Context, concept, content string, confidence float64, source string) error {
	timer := logging.StartTimer(logging.CategoryStore, "StoreKnowledgeAtomWithEmbedding")
	defer timer.Stop()

	// 1. Store to knowledge_atoms table (existing behavior)
	if err := s.StoreKnowledgeAtom(concept, content, confidence, source); err != nil {
		return err
	}

	s.embedKnowledgeAtom(ctx, KnowledgeAtom{Concept: concept, Content: content, Confidence: confidence})
	return nil
}

func (s *LocalStore) embedKnowledgeAtom(ctx context.Context, atom KnowledgeAtom) {
	concept, content, confidence := atom.Concept, atom.Content, atom.Confidence
	// 2. Also store to vectors table with embedding for semantic search
	// This makes knowledge atoms discoverable via VectorRecallSemanticFiltered.
	// The engine pointer is snapshotted under RLock: SetEmbeddingEngine
	// writes it under mu, so a bare read races.
	s.mu.RLock()
	hasEngine := s.embeddingEngine != nil
	s.mu.RUnlock()
	// An atom with no text is stored but has nothing to embed.
	if hasEngine && strings.TrimSpace(content) != "" {
		metadata := map[string]any{
			"content_type": "knowledge_atom",
			"concept":      concept,
			"confidence":   confidence,
		}
		if atom.ID != 0 {
			metadata["knowledge_atom_id"] = atom.ID
		}
		if err := s.StoreVectorWithEmbedding(ctx, content, metadata); err != nil {
			// Log but don't fail - the knowledge atom is still stored. The
			// count is kept because a swallowed failure per atom is how an
			// entire init run stored its largest documents unsearchable
			// while reporting success (2026-10-27).
			knowledgeEmbeddingFailures.Add(1)
			logging.Get(logging.CategoryStore).Warn(
				"Failed to store embedding for knowledge atom %s: %v (atom still stored)",
				concept, err)
		} else {
			logging.StoreDebug("Knowledge atom stored with embedding: concept=%s", concept)
		}
	} else {
		logging.StoreDebug("Knowledge atom stored without embedding (no engine): concept=%s", concept)
	}

}

// SearchKnowledgeAtomsSemantic performs semantic search over knowledge atoms.
// It uses the embedding engine to find atoms whose content is semantically
// similar to the query, regardless of exact keyword matches.
// Returns atoms sorted by semantic similarity (highest first).
func (s *LocalStore) SearchKnowledgeAtomsSemantic(ctx context.Context, query string, limit int) ([]KnowledgeAtom, error) {
	timer := logging.StartTimer(logging.CategoryStore, "SearchKnowledgeAtomsSemantic")
	defer timer.Stop()

	s.mu.RLock()
	hasEngine := s.embeddingEngine != nil
	s.mu.RUnlock()
	if !hasEngine {
		logging.StoreDebug("Semantic search unavailable: no embedding engine")
		return nil, nil
	}

	// Use VectorRecallSemanticFiltered to find knowledge atoms by content_type
	entries, err := s.VectorRecallSemanticFiltered(ctx, query, limit, "content_type", "knowledge_atom")
	if err != nil {
		logging.Get(logging.CategoryStore).Error("Semantic search failed: %v", err)
		return nil, err
	}

	if len(entries) == 0 {
		logging.StoreDebug("Semantic search returned 0 results for query: %s", types.Ellipsize(query, 50))
		return nil, nil
	}

	// Convert VectorEntry → KnowledgeAtom using concept from metadata
	var atoms []KnowledgeAtom
	for _, entry := range entries {
		atom := KnowledgeAtom{
			Content: entry.Content,
		}

		// Extract concept from metadata if available
		if concept, ok := entry.Metadata["concept"].(string); ok {
			atom.Concept = concept
		}

		// Extract confidence from metadata if available
		if conf, ok := entry.Metadata["confidence"].(float64); ok {
			atom.Confidence = conf
		} else {
			atom.Confidence = 0.8 // Default confidence for semantic results
		}

		// Include similarity score in confidence (blend 70% original, 30% similarity)
		if similarity, ok := entry.Metadata["similarity"].(float64); ok {
			atom.Confidence = atom.Confidence*0.7 + similarity*0.3
		}

		atoms = append(atoms, atom)
	}

	logging.StoreDebug("Semantic search returned %d knowledge atoms for query: %s",
		len(atoms), types.Ellipsize(query, 50))
	return atoms, nil
}
