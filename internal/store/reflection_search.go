package store

import (
	"codenerd/internal/embedding"
	"context"
	"database/sql"
	"fmt"
	"math"
	"os"
	"sort"
	"strings"
	"time"

	"codenerd/internal/logging"
)

// TraceRecallHit represents a semantic recall hit for a trace descriptor.
type TraceRecallHit struct {
	TraceID          string
	Score            float64
	Summary          string
	Outcome          string
	ShardType        string
	CreatedAt        time.Time
	EmbeddingModelID string
	EmbeddingDim     int
	EmbeddingTask    string
}

// LearningRecallHit represents a semantic recall hit for a learning handle.
type LearningRecallHit struct {
	LearningID       int64
	Score            float64
	Predicate        string
	Summary          string
	ShardType        string
	LearnedAt        time.Time
	SourceCampaign   string
	Confidence       float64
	EmbeddingModelID string
	EmbeddingDim     int
	EmbeddingTask    string
}

// RecallLearningContentContext hydrates one ranked hit from its saved fact.
// Semantic handles are short search descriptors, not complete evidence. Keep
// this read bounded and redacted; oversized facts remain explicitly unknown.
func (ls *LearningStore) RecallLearningContentContext(ctx context.Context, hit LearningRecallHit) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	db, err := ls.getDB(hit.ShardType)
	if err != nil {
		return "", err
	}
	var raw string
	err = db.QueryRowContext(ctx, `SELECT CASE WHEN length(fact_args) <= 16384 THEN fact_args ELSE '' END
		FROM learnings WHERE id = ? AND shard_type = ?`, hit.LearningID, hit.ShardType).Scan(&raw)
	if err != nil {
		return "", err
	}
	if raw == "" {
		return "", fmt.Errorf("learning %d exceeds recall content limit", hit.LearningID)
	}
	args, err := decodeLearningArgs(raw)
	if err != nil {
		return "", err
	}
	content := combinedKeyPattern.ReplaceAllString(joinArgs(args), "${1}[redacted]")
	return combinedSecretPattern.ReplaceAllString(content, "[redacted]"), nil
}

// RecallTracesByEmbedding returns top trace hits for a query embedding.
func (s *LocalStore) RecallTracesByEmbedding(query []float32, limit int) ([]TraceRecallHit, error) {
	timer := logging.StartTimer(logging.CategoryStore, "RecallTracesByEmbedding")
	defer timer.Stop()

	if s == nil || s.db == nil || len(query) == 0 {
		return nil, nil
	}
	if limit <= 0 {
		limit = 5
	}

	if s.vectorExt.Load() && tableExists(s.db, "reasoning_traces_vec") {
		hits, err := s.recallTraceVec(query, limit)
		if err == nil {
			return hits, nil
		}
		logging.Get(logging.CategoryStore).Error("vec search failed for traces: %v", err)
	} else {
		// sqlite-vec availability covers three genuinely different conditions that
		// need different fixes (extension capability missing vs. table missing).
		// Report which one so the operator is not sent to the wrong layer
		// (build flags vs. DB state). Kept at Warn — fallback is recoverable.
		vecTableExists := tableExists(s.db, "reasoning_traces_vec")
		if !s.vectorExt.Load() && !vecTableExists {
			logging.Get(logging.CategoryStore).Warn("sqlite-vec not available; falling back from ANN to lexical search: vectorExt=false and table %q does not exist", "reasoning_traces_vec")
		} else if !s.vectorExt.Load() {
			logging.Get(logging.CategoryStore).Warn("sqlite-vec not available; falling back from ANN to lexical search: vectorExt=false (extension not available; table %q exists)", "reasoning_traces_vec")
		} else {
			logging.Get(logging.CategoryStore).Warn("sqlite-vec not available; falling back from ANN to lexical search: table %q does not exist (vectorExt=true)", "reasoning_traces_vec")
		}
	}

	return nil, fmt.Errorf("ANN search failed (sqlite-vec required)")
}

// RecallTracesLexical falls back to keyword search on descriptors.
func (s *LocalStore) RecallTracesLexical(query string, limit int) ([]TraceRecallHit, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 5
	}

	keywords := extractKeywords(query, 4)
	if len(keywords) == 0 {
		return nil, nil
	}

	var conditions []string
	var args []any
	for _, kw := range keywords {
		conditions = append(conditions, "LOWER(summary_descriptor) LIKE ?")
		args = append(args, "%"+strings.ToLower(kw)+"%")
	}
	querySQL := fmt.Sprintf(`
			SELECT id, COALESCE(summary_descriptor, ''), shard_type, success, created_at,
			       COALESCE(embedding_model_id, ''), COALESCE(embedding_dim, 0), COALESCE(embedding_task, '')
			FROM reasoning_traces
			WHERE %s
			ORDER BY created_at DESC
			LIMIT ?`, strings.Join(conditions, " OR "))
	args = append(args, limit*3)

	rows, err := s.db.Query(querySQL, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var hits []TraceRecallHit
	for rows.Next() {
		var hit TraceRecallHit
		var success bool
		var createdAt sql.NullTime
		if err := rows.Scan(&hit.TraceID, &hit.Summary, &hit.ShardType, &success, &createdAt, &hit.EmbeddingModelID, &hit.EmbeddingDim, &hit.EmbeddingTask); err != nil {
			continue
		}
		if createdAt.Valid {
			hit.CreatedAt = createdAt.Time
		}
		if success {
			hit.Outcome = "success"
		} else {
			hit.Outcome = "failure"
		}
		hit.Score = lexicalScore(hit.Summary, keywords)
		hits = append(hits, hit)
	}

	sort.Slice(hits, func(i, j int) bool { return hits[i].Score > hits[j].Score })
	if len(hits) > limit {
		hits = hits[:limit]
	}
	return hits, nil
}

// QueryEmbedding is a query vector with the identity of the engine that
// produced it. A cosine between vectors of two embedding spaces is not a
// similarity, so semantic recall compares a query only with rows embedded by
// the same engine at the same dimension for the document role a query is
// paired with.
type QueryEmbedding struct {
	Vector []float32
	// ModelID is the producing engine's name (EmbeddingEngine.Name()), the
	// identity rows are stamped with (embedding_model_id).
	ModelID string
}

// learningDocumentTask is the task learnings are embedded with (the
// reflection worker's refresh), the document role a retrieval query pairs
// with.
func learningDocumentTask() string {
	return embedding.SelectTaskType(embedding.ContentTypeKnowledgeAtom, false)
}

// RecallLearningsByEmbeddingContext returns the top learning hits for a query
// embedding across shards, bounded by the caller's deadline. Only rows the
// query's engine embedded, at its dimension, as learning documents are
// ranked: the eligibility filter runs before each shard's top-k and before
// the global cut, so foreign rows never displace comparable ones. A row
// embedded by another engine (an unmigrated index after a model change)
// stays reachable lexically. A query without a producer identity is refused.
func (ls *LearningStore) RecallLearningsByEmbeddingContext(ctx context.Context, query QueryEmbedding, limit int) ([]LearningRecallHit, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	timer := logging.StartTimer(logging.CategoryStore, "RecallLearningsByEmbedding")
	defer timer.Stop()

	if ls == nil || len(query.Vector) == 0 {
		return nil, nil
	}
	if strings.TrimSpace(query.ModelID) == "" {
		return nil, fmt.Errorf("learning recall: the query embedding names no producing engine; its space cannot be matched")
	}
	nonzero := false
	for _, f := range query.Vector {
		if math.IsNaN(float64(f)) || math.IsInf(float64(f), 0) {
			return nil, fmt.Errorf("learning recall: query embedding must be finite")
		}
		nonzero = nonzero || f != 0
	}
	if !nonzero {
		return nil, fmt.Errorf("learning recall: query embedding has no direction")
	}
	if limit <= 0 {
		limit = 5
	}

	shards := ls.listShardTypes()
	var all []LearningRecallHit
	for _, shardType := range shards {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		hits, err := ls.recallLearningsInShard(ctx, query, shardType, limit)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			continue
		}
		all = append(all, hits...)
	}

	if len(all) == 0 {
		return nil, nil
	}

	sort.Slice(all, func(i, j int) bool {
		if all[i].Score != all[j].Score {
			return all[i].Score > all[j].Score
		}
		if all[i].ShardType != all[j].ShardType {
			return all[i].ShardType < all[j].ShardType
		}
		return all[i].LearningID < all[j].LearningID
	})
	if len(all) > limit {
		all = all[:limit]
	}
	// Preserve signed cosine through both cuts. The prompt receives the
	// existing [0,1] evidence score after the nearest rows are selected.
	for i := range all {
		all[i].Score = clampScore(all[i].Score)
	}
	return all, nil
}

// RecallLearningsLexical falls back to keyword search on semantic handles.
func (ls *LearningStore) RecallLearningsLexical(query string, limit int) ([]LearningRecallHit, error) {
	return ls.RecallLearningsLexicalContext(context.Background(), query, limit)
}

// RecallLearningsLexicalContext recalls saved facts without requiring embeddings.
func (ls *LearningStore) RecallLearningsLexicalContext(ctx context.Context, query string, limit int) ([]LearningRecallHit, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if ls == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 5
	}
	keywords := extractKeywords(query, 4)
	if len(keywords) == 0 {
		return nil, nil
	}

	shards := ls.listShardTypes()
	var all []LearningRecallHit
	for _, shardType := range shards {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		hits, err := ls.recallLearningsLexicalInShard(ctx, shardType, keywords, limit)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			continue
		}
		all = append(all, hits...)
	}

	if len(all) == 0 {
		return nil, nil
	}
	sort.SliceStable(all, func(i, j int) bool {
		if all[i].Score != all[j].Score {
			return all[i].Score > all[j].Score
		}
		return all[i].LearnedAt.After(all[j].LearnedAt)
	})
	if len(all) > limit {
		all = all[:limit]
	}
	return all, nil
}

func (s *LocalStore) recallTraceVec(query []float32, limit int) ([]TraceRecallHit, error) {
	queryBlob := encodeFloat32Slice(query)
	rows, err := s.db.Query(`
		SELECT rt.id, COALESCE(rt.summary_descriptor, ''), rt.shard_type, rt.success, rt.created_at,
		       COALESCE(rt.embedding_model_id, ''), COALESCE(rt.embedding_dim, 0), COALESCE(rt.embedding_task, ''),
		       vec_distance_cosine(v.embedding, ?) AS distance
		FROM reasoning_traces_vec v
		JOIN reasoning_traces rt ON rt.id = v.trace_id
		ORDER BY distance ASC
		LIMIT ?`, queryBlob, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var hits []TraceRecallHit
	for rows.Next() {
		var hit TraceRecallHit
		var distance sql.NullFloat64
		var createdAt sql.NullTime
		var success bool
		if err := rows.Scan(&hit.TraceID, &hit.Summary, &hit.ShardType, &success, &createdAt, &hit.EmbeddingModelID, &hit.EmbeddingDim, &hit.EmbeddingTask, &distance); err != nil {
			continue
		}
		if createdAt.Valid {
			hit.CreatedAt = createdAt.Time
		}
		if success {
			hit.Outcome = "success"
		} else {
			hit.Outcome = "failure"
		}
		if distance.Valid {
			hit.Score = clampScore(1 - distance.Float64)
		}
		hits = append(hits, hit)
	}
	return hits, nil
}

func (ls *LearningStore) recallLearningsInShard(ctx context.Context, query QueryEmbedding, shardType string, limit int) ([]LearningRecallHit, error) {
	db, err := ls.getDB(shardType)
	if err != nil {
		return nil, err
	}

	var hasIndex bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='learnings_vec')`).Scan(&hasIndex); err != nil {
		return nil, err
	}
	if hasIndex {
		// Persisted shards can have current canonical embeddings but a legacy
		// index, so reflection has no updates to trigger its migration. Ensure
		// the version columns before preparing the versioned recall query.
		if err := ensureLearningVecTable(db, len(query.Vector)); err != nil {
			return nil, fmt.Errorf("ensure learning vector index for shard %q: %w", shardType, err)
		}
		queryBlob := encodeFloat32Slice(query.Vector)
		// sqlite-vec yields SQL NULL for undefined cosine, which ascending
		// sorts would rank first. Exclude invalid distances before LIMIT.
		// The guard covers the cosine range [0,2] with room for rounding.
		rows, err := db.QueryContext(ctx, `
			WITH distances AS MATERIALIZED (
				SELECT l.id, vec_distance_cosine(v.embedding, ?) AS distance
				FROM learnings_vec v
				JOIN learnings l ON l.id = v.learning_id
				WHERE l.embedding_model_id = ? AND l.embedding_dim = ? AND l.embedding_task = ?
				  AND v.embedding_model_id = l.embedding_model_id
				  AND v.embedding_task = l.embedding_task
				  AND v.handle_hash = COALESCE(l.handle_hash, '')
			), nearest AS (
				SELECT id, distance
				FROM distances WHERE distance BETWEEN -1.0 AND 3.0
				ORDER BY distance ASC, id ASC
				LIMIT ?
			)
			SELECT l.id, COALESCE(l.semantic_handle, ''), l.fact_predicate, l.shard_type, l.learned_at,
			       COALESCE(l.embedding_model_id, ''), COALESCE(l.embedding_dim, 0), COALESCE(l.embedding_task, ''),
			       1.0 - n.distance, COALESCE(l.source_campaign, ''), COALESCE(l.confidence, 0)
			FROM nearest n JOIN learnings l ON l.id = n.id
			ORDER BY n.distance ASC, n.id ASC`, queryBlob, query.ModelID, len(query.Vector), learningDocumentTask(), limit)
		if err == nil {
			defer rows.Close()
			var hits []LearningRecallHit
			for rows.Next() {
				var hit LearningRecallHit
				if err := rows.Scan(&hit.LearningID, &hit.Summary, &hit.Predicate, &hit.ShardType, &hit.LearnedAt, &hit.EmbeddingModelID, &hit.EmbeddingDim, &hit.EmbeddingTask, &hit.Score, &hit.SourceCampaign, &hit.Confidence); err != nil {
					return nil, fmt.Errorf("scan learning recall result for shard %q: %w", shardType, err)
				}
				hits = append(hits, hit)
			}
			return hits, rows.Err()
		}
		logging.Get(logging.CategoryStore).Error("vec search failed for learnings: %v", err)
	} else {
		// Two genuinely different conditions land here and they need different
		// fixes, so do not report them with the same message or the same
		// severity. Blaming sqlite-vec for a cold index sends the operator to
		// build flags when the real answer is "the reflection worker has not
		// embedded anything for this shard yet", which resolves on its own.
		var vecVersion string
		vecErr := db.QueryRowContext(ctx, "SELECT vec_version()").Scan(&vecVersion)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if vecErr == nil {
			// Extension is present; syncLearningVectorIndex simply has not run
			// for this shard yet (no embedded learnings => no table). Expected
			// on a cold or low-learning store, so this is not a warning.
			logging.StoreDebug("learning ANN index not built yet for shard %q (table %q absent, sqlite-vec present); using lexical search", shardType, "learnings_vec")
		} else {
			// Genuine capability loss: the binary or handle cannot do vec0 at
			// all, so ANN will never work here until the build/link is fixed.
			logging.Get(logging.CategoryStore).Error("sqlite-vec not available; ANN search degraded to lexical for shard %q: vec0 unsupported on this handle and table %q does not exist", shardType, "learnings_vec")
		}
	}

	return nil, fmt.Errorf("ANN search failed (sqlite-vec required)")
}

func (ls *LearningStore) recallLearningsLexicalInShard(ctx context.Context, shardType string, keywords []string, limit int) ([]LearningRecallHit, error) {
	db, err := ls.getDB(shardType)
	if err != nil {
		return nil, err
	}

	// Match keywords against the semantic handle AND the raw predicate/args so
	// newly saved rows and legacy rows with NULL or
	// empty handles remain lexically discoverable without any embedding.
	//
	// The candidate window is ranked by keyword coverage first and recency
	// second, then capped. It used to be the newest limit*3 matches, scored
	// afterwards: an older learning matching every keyword lost to fifteen
	// newer ones matching one, and the global sort could not bring it back
	// (audit learning-lexical-candidate-window). The SQL coverage counts the
	// raw columns; the Go score below also reads a legacy row's synthesized
	// handle, which adds only words built from those same columns plus the
	// shard name.
	var conditions, coverage []string
	var whereArgs, coverArgs []any
	escape := strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`)
	for _, kw := range keywords {
		pat := "%" + escape.Replace(strings.ToLower(kw)) + "%"
		match := `(LOWER(COALESCE(semantic_handle, '')) LIKE ? ESCAPE '\' OR LOWER(fact_predicate) LIKE ? ESCAPE '\' OR LOWER(fact_args) LIKE ? ESCAPE '\')`
		conditions = append(conditions, match)
		coverage = append(coverage, "(CASE WHEN "+match+" THEN 1 ELSE 0 END)")
		whereArgs = append(whereArgs, pat, pat, pat)
		coverArgs = append(coverArgs, pat, pat, pat)
	}
	querySQL := fmt.Sprintf(`
			SELECT id, shard_type, fact_predicate, COALESCE(semantic_handle, ''), fact_args, learned_at,
			       COALESCE(embedding_model_id, ''), COALESCE(embedding_dim, 0), COALESCE(embedding_task, ''),
			       COALESCE(source_campaign, ''), COALESCE(confidence, 0)
			FROM learnings
			WHERE %s
			ORDER BY (%s) DESC, learned_at DESC
			LIMIT ?`, strings.Join(conditions, " OR "), strings.Join(coverage, " + "))
	args := append(append(whereArgs, coverArgs...), limit*3)

	rows, err := db.QueryContext(ctx, querySQL, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var hits []LearningRecallHit
	for rows.Next() {
		var hit LearningRecallHit
		var argsJSON string
		if err := rows.Scan(&hit.LearningID, &hit.ShardType, &hit.Predicate, &hit.Summary, &argsJSON, &hit.LearnedAt, &hit.EmbeddingModelID, &hit.EmbeddingDim, &hit.EmbeddingTask, &hit.SourceCampaign, &hit.Confidence); err != nil {
			return nil, err
		}
		// Reuse the canonical handle builder for rows that predate handles
		// instead of inventing a summary; this mirrors what Save now stores.
		effective := strings.TrimSpace(hit.Summary)
		if effective == "" {
			var factArgs []any
			if argsJSON != "" {
				var err error
				factArgs, err = decodeLearningArgs(argsJSON)
				if err != nil {
					return nil, fmt.Errorf("decode learning %d: %w", hit.LearningID, err)
				}
			}
			effective = buildLearningHandle(hit.ShardType, hit.Predicate, factArgs)
			hit.Summary = effective
		}
		// Score against handle plus predicate/args so legacy NULL-handle rows
		// rank on their actual saved content.
		combined := effective + " " + hit.Predicate + " " + argsJSON
		hit.Score = lexicalScore(combined, keywords)
		hits = append(hits, hit)
	}
	return hits, rows.Err()
}

func (ls *LearningStore) listShardTypes() []string {
	ls.mu.RLock()
	seen := make(map[string]struct{})
	for shardType := range ls.dbs {
		seen[shardType] = struct{}{}
	}
	ls.mu.RUnlock()
	for _, shardType := range ls.listShardTypesFromDisk() {
		if shardType == "" {
			continue
		}
		seen[shardType] = struct{}{}
	}
	if len(seen) == 0 {
		return nil
	}
	shards := make([]string, 0, len(seen))
	for shardType := range seen {
		shards = append(shards, shardType)
	}
	sort.Strings(shards)
	return shards
}

func (ls *LearningStore) listShardTypesFromDisk() []string {
	if ls.basePath == "" {
		return nil
	}
	entries, err := os.ReadDir(ls.basePath)
	if err != nil {
		return []string{"coder", "tester", "reviewer", "researcher"}
	}
	var shards []string
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if before, ok := strings.CutSuffix(name, "_learnings.db"); ok {
			shardType := before
			if shardType != "" {
				shards = append(shards, shardType)
			}
		}
	}
	if len(shards) == 0 {
		shards = []string{"coder", "tester", "reviewer", "researcher"}
	}
	return shards
}

func extractKeywords(text string, max int) []string {
	if max <= 0 {
		max = 4
	}
	words := strings.Fields(strings.ToLower(text))
	var keywords []string
	for _, word := range words {
		word = strings.Trim(word, ".,:;()[]{}<>\"'")
		if len(word) < 4 {
			continue
		}
		keywords = append(keywords, word)
		if len(keywords) >= max {
			break
		}
	}
	return keywords
}

func lexicalScore(text string, keywords []string) float64 {
	if len(keywords) == 0 {
		return 0
	}
	textLower := strings.ToLower(text)
	matches := 0
	for _, kw := range keywords {
		if strings.Contains(textLower, kw) {
			matches++
		}
	}
	score := float64(matches) / float64(len(keywords))
	if score < 0.3 {
		score = 0.3
	}
	return clampScore(score)
}
