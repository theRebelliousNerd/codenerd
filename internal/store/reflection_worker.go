package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"codenerd/internal/config"
	"codenerd/internal/embedding"
	"codenerd/internal/logging"
)

const (
	reflectionWorkerInterval = 45 * time.Second
	reflectionBatchSize      = 32
)

// SetReflectionConfig configures reflection embedding for the LocalStore.
func (s *LocalStore) SetReflectionConfig(cfg config.ReflectionConfig) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.reflectionCfg = &cfg
	enabled := cfg.Enabled
	running := s.reflectionStop != nil
	s.mu.Unlock()

	if enabled {
		s.startReflectionWorker()
		return
	}
	if running {
		s.stopReflectionWorker()
	}
}

func (s *LocalStore) startReflectionWorker() {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.reflectionStop != nil {
		s.mu.Unlock()
		return
	}
	if s.embeddingEngine == nil || s.reflectionCfg == nil || !s.reflectionCfg.Enabled {
		s.mu.Unlock()
		return
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	s.reflectionStop = stop
	s.reflectionDone = done
	s.mu.Unlock()

	go s.runReflectionWorker(stop, done)
}

func (s *LocalStore) stopReflectionWorker() {
	if s == nil {
		return
	}
	s.mu.Lock()
	stop := s.reflectionStop
	done := s.reflectionDone
	s.reflectionStop = nil
	s.reflectionDone = nil
	s.mu.Unlock()

	if stop != nil {
		close(stop)
	}
	if done != nil {
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
	}
}

func (s *LocalStore) runReflectionWorker(stop <-chan struct{}, done chan<- struct{}) {
	defer close(done)

	ticker := time.NewTicker(reflectionWorkerInterval)
	defer ticker.Stop()

	// No immediate processReflectionCycle: one-shot CLI (create/spawn) boots
	// and exits within seconds. An immediate cycle can hold SQLite (and a 45s
	// embed timeout) while LocalDB.Close runs, stalling Windows process exit.
	// Long-lived sessions still embed on the first ticker tick.
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			s.processReflectionCycle()
		}
	}
}

func (s *LocalStore) processReflectionCycle() {
	if s == nil || s.traceStore == nil {
		return
	}

	s.mu.RLock()
	cfg := s.reflectionCfg
	engine := s.embeddingEngine
	s.mu.RUnlock()

	if cfg == nil || !cfg.Enabled || engine == nil {
		return
	}

	expectedTask := embedding.SelectTaskType(embedding.ContentTypeDocumentation, false)
	expectedModel := engine.Name()
	expectedDim := engine.Dimensions()

	backlog := 0
	if count, err := s.traceStore.CountTraceEmbeddingBacklog(expectedModel, expectedDim, expectedTask); err == nil {
		backlog = count
	}
	prioritizeFailures := cfg.BacklogWatermark > 0 && backlog > cfg.BacklogWatermark

	batchSize := reflectionBatchSize
	if prioritizeFailures && batchSize > 16 {
		batchSize = 16
	}

	candidates, err := s.traceStore.ListTraceEmbeddingCandidates(batchSize, prioritizeFailures, expectedModel, expectedDim, expectedTask)
	if err != nil {
		return
	}
	if prioritizeFailures && len(candidates) < batchSize {
		// Failure priority must not strand an idle successful backlog. Fill
		// unused slots, keeping the failures first and each trace only once.
		remaining, err := s.traceStore.ListTraceEmbeddingCandidates(batchSize, false, expectedModel, expectedDim, expectedTask)
		if err != nil {
			return
		}
		seen := make(map[string]bool, len(candidates))
		for _, candidate := range candidates {
			seen[candidate.ID] = true
		}
		for _, candidate := range remaining {
			if len(candidates) >= batchSize {
				break
			}
			if !seen[candidate.ID] {
				candidates = append(candidates, candidate)
				seen[candidate.ID] = true
			}
		}
	}
	if len(candidates) == 0 {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	updates, embedCount, err := s.buildTraceEmbeddingUpdates(ctx, candidates, engine, expectedTask, expectedModel, expectedDim, false)
	if err != nil || len(updates) == 0 {
		return
	}

	if err := s.traceStore.ApplyTraceEmbeddingUpdates(updates); err != nil {
		logging.Get(logging.CategoryStore).Warn("Trace embedding update failed: %v", err)
		return
	}

	if err := s.syncTraceVectorIndex(updates, expectedDim); err != nil {
		logging.Get(logging.CategoryStore).Warn("Trace vector index update failed: %v", err)
	}

	logging.StoreDebug("Reflection trace embedder updated %d traces (embedded=%d)", len(updates), embedCount)
}

func (s *LocalStore) buildTraceEmbeddingUpdates(ctx context.Context, candidates []TraceEmbeddingCandidate, engine embedding.EmbeddingEngine, expectedTask, expectedModel string, expectedDim int, forceEmbed bool) ([]TraceEmbeddingUpdate, int, error) {
	type embedTarget struct {
		idx  int
		text string
	}

	updates := make([]TraceEmbeddingUpdate, 0, len(candidates))
	targets := make([]embedTarget, 0, len(candidates))

	for _, c := range candidates {
		desc := strings.TrimSpace(c.SummaryDescriptor)
		descVersion := c.DescriptorVersion
		descHash := strings.TrimSpace(c.DescriptorHash)
		descUpdated := false

		if desc == "" || descVersion != traceDescriptorVersion {
			desc = buildTraceDescriptor(c)
			descVersion = traceDescriptorVersion
			descUpdated = true
		}
		if desc != "" {
			computedHash := computeDescriptorHash(desc)
			if descHash == "" || computedHash != descHash {
				descHash = computedHash
				descUpdated = true
			}
		}

		update := TraceEmbeddingUpdate{
			ID:                c.ID,
			SummaryDescriptor: desc,
			DescriptorVersion: descVersion,
			DescriptorHash:    descHash,
			Embedding:         c.Embedding,
			EmbeddingModelID:  c.EmbeddingModelID,
			EmbeddingDim:      c.EmbeddingDim,
			EmbeddingTask:     c.EmbeddingTask,
		}

		needEmbed := forceEmbed || descUpdated || len(c.Embedding) == 0 || c.EmbeddingModelID != expectedModel || c.EmbeddingDim != expectedDim || c.EmbeddingTask != expectedTask
		if needEmbed && desc != "" {
			update.Embedding = nil
			update.EmbeddingModelID = ""
			update.EmbeddingDim = 0
			update.EmbeddingTask = ""
			targets = append(targets, embedTarget{idx: len(updates), text: desc})
		}

		updates = append(updates, update)
	}

	embedded := 0
	if len(targets) == 0 {
		return updates, embedded, nil
	}

	texts := make([]string, len(targets))
	for i, target := range targets {
		texts[i] = target.text
	}
	vecs := embedReflectionTargets(ctx, engine, expectedTask, texts)
	for i, target := range targets {
		if i >= len(vecs) {
			break
		}
		vec := vecs[i]
		if len(vec) == 0 {
			continue
		}
		updates[target.idx].Embedding = encodeFloat32Slice(vec)
		updates[target.idx].EmbeddingModelID = expectedModel
		updates[target.idx].EmbeddingDim = len(vec)
		updates[target.idx].EmbeddingTask = expectedTask
		embedded++
	}

	return updates, embedded, nil
}

// embedReflectionTargets embeds descriptor texts for the reflection builders:
// task-aware per-item embedding when the engine supports it, batch otherwise,
// per-item fallback when the batch fails. Returned vecs align with texts;
// failed items are nil so the caller skips them.
func embedReflectionTargets(ctx context.Context, engine embedding.EmbeddingEngine, expectedTask string, texts []string) [][]float32 {
	if taskAware, ok := engine.(embedding.TaskTypeAwareEngine); ok {
		vecs := make([][]float32, len(texts))
		for i, text := range texts {
			vec, err := taskAware.EmbedWithTask(ctx, text, expectedTask)
			if err != nil || len(vec) == 0 {
				continue
			}
			vecs[i] = vec
		}
		return vecs
	}
	vecs, err := engine.EmbedBatch(ctx, texts)
	if err != nil {
		vecs = make([][]float32, len(texts))
		for i, text := range texts {
			vec, embedErr := engine.Embed(ctx, text)
			if embedErr != nil {
				continue
			}
			vecs[i] = vec
		}
	}
	return vecs
}

func (s *LocalStore) syncTraceVectorIndex(updates []TraceEmbeddingUpdate, dim int) error {
	if s == nil || s.db == nil || !s.vectorExt.Load() {
		return nil
	}
	if dim <= 0 {
		return nil
	}
	if err := s.ensureTraceVecTable(dim); err != nil {
		return err
	}

	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	deleteStmt, err := tx.Prepare("DELETE FROM reasoning_traces_vec WHERE trace_id = ?")
	if err != nil {
		_ = tx.Rollback()
		return err
	}
	insertStmt, err := tx.Prepare("INSERT INTO reasoning_traces_vec (trace_id, embedding) VALUES (?, ?)")
	if err != nil {
		_ = deleteStmt.Close()
		_ = tx.Rollback()
		return err
	}

	for _, update := range updates {
		if _, err := deleteStmt.Exec(update.ID); err != nil {
			_ = tx.Rollback()
			_ = deleteStmt.Close()
			_ = insertStmt.Close()
			return err
		}
		if len(update.Embedding) == 0 {
			continue
		}
		if _, err := insertStmt.Exec(update.ID, update.Embedding); err != nil {
			_ = tx.Rollback()
			_ = deleteStmt.Close()
			_ = insertStmt.Close()
			return err
		}
	}

	_ = deleteStmt.Close()
	_ = insertStmt.Close()
	return tx.Commit()
}

func (s *LocalStore) ensureTraceVecTable(dim int) error {
	if s.db == nil {
		return fmt.Errorf("no database")
	}
	// Create-only-if-missing. This used to DROP and recreate on every call,
	// and syncTraceVectorIndex calls it on every reflection cycle and every
	// force-rebuild batch — wiping the whole trace ANN index, then
	// re-inserting only the current batch. Indexed traces vanished from ANN
	// search every 45 seconds and never came back. Model switches rebuild
	// explicitly in the force flows instead.
	if tableExists(s.db, "reasoning_traces_vec") {
		return nil
	}
	query := fmt.Sprintf("CREATE VIRTUAL TABLE reasoning_traces_vec USING vec0(embedding float[%d], trace_id TEXT)", dim)
	if _, err := s.db.Exec(query); err != nil {
		return err
	}
	return nil
}

// rebuildTraceVecTable drops and recreates the trace ANN index. Only the
// force re-embed flow calls this; the incremental sync path must never drop.
func (s *LocalStore) rebuildTraceVecTable(dim int) error {
	if s.db == nil {
		return fmt.Errorf("no database")
	}
	if _, err := s.db.Exec("DROP TABLE IF EXISTS reasoning_traces_vec"); err != nil {
		return err
	}
	query := fmt.Sprintf("CREATE VIRTUAL TABLE reasoning_traces_vec USING vec0(embedding float[%d], trace_id TEXT)", dim)
	if _, err := s.db.Exec(query); err != nil {
		return err
	}
	return nil
}

// SetEmbeddingEngine configures the embedding engine for learning reflection.
func (ls *LearningStore) SetEmbeddingEngine(engine embedding.EmbeddingEngine) {
	if ls == nil {
		return
	}
	ls.mu.Lock()
	ls.embeddingEngine = engine
	ls.mu.Unlock()

	ls.startLearningReflectionWorker()
}

// SetReflectionConfig configures reflection embedding for the LearningStore.
func (ls *LearningStore) SetReflectionConfig(cfg config.ReflectionConfig) {
	if ls == nil {
		return
	}
	ls.mu.Lock()
	if !cfg.Enabled {
		ls.mu.Unlock()
		ls.stopLearningReflectionWorker()
		return
	}
	ls.mu.Unlock()
	ls.startLearningReflectionWorker()
}

func (ls *LearningStore) startLearningReflectionWorker() {
	if ls == nil {
		return
	}
	ls.mu.Lock()
	if ls.workerStop != nil {
		ls.mu.Unlock()
		return
	}
	if ls.embeddingEngine == nil {
		ls.mu.Unlock()
		return
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	ls.workerStop = stop
	ls.workerDone = done
	ls.mu.Unlock()

	go ls.runLearningReflectionWorker(stop, done)
}

func (ls *LearningStore) stopLearningReflectionWorker() {
	if ls == nil {
		return
	}
	ls.mu.Lock()
	stop := ls.workerStop
	done := ls.workerDone
	ls.workerStop = nil
	ls.workerDone = nil
	ls.mu.Unlock()

	if stop != nil {
		close(stop)
	}
	if done != nil {
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
	}
}

func (ls *LearningStore) runLearningReflectionWorker(stop <-chan struct{}, done chan<- struct{}) {
	defer close(done)

	ticker := time.NewTicker(reflectionWorkerInterval)
	defer ticker.Stop()

	// No immediate cycle — same one-shot CLI / SQLite close race as LocalStore.
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			ls.processLearningReflectionCycle()
		}
	}
}

func (ls *LearningStore) processLearningReflectionCycle() {
	if ls == nil {
		return
	}

	ls.mu.RLock()
	engine := ls.embeddingEngine
	ls.mu.RUnlock()
	if engine == nil {
		return
	}

	expectedTask := embedding.SelectTaskType(embedding.ContentTypeKnowledgeAtom, false)
	expectedModel := engine.Name()
	expectedDim := engine.Dimensions()

	shardTypes, err := ls.listShardTypes()
	if err != nil {
		logging.Get(logging.CategoryStore).Warn("Discover learning shards for reflection: %v", err)
		return
	}
	if len(shardTypes) == 0 {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	for _, shardType := range shardTypes {
		db, err := ls.getExistingDB(shardType)
		if err != nil {
			logging.Get(logging.CategoryStore).Warn("Open learning shard %s for reflection: %v", shardType, err)
			continue
		}
		if tableExists(db, "learnings_vec") {
			if err := ensureLearningVecTable(db, expectedDim); err != nil {
				logging.Get(logging.CategoryStore).Warn("Learning vector index upgrade failed for %s: %v", shardType, err)
			}
		}

		backlog := 0
		if count, err := ls.CountLearningEmbeddingBacklog(shardType, expectedModel, expectedDim, expectedTask); err == nil {
			backlog = count
		}
		batchSize := reflectionBatchSize
		if backlog > 0 && batchSize > 16 {
			batchSize = 16
		}

		candidates, err := ls.ListLearningEmbeddingCandidates(shardType, batchSize, expectedModel, expectedDim, expectedTask)
		if err != nil || len(candidates) == 0 {
			continue
		}

		updates, embedCount, err := ls.buildLearningEmbeddingUpdates(ctx, candidates, engine, expectedTask, expectedModel, expectedDim, false)
		if err != nil || len(updates) == 0 {
			continue
		}

		if err := ls.ApplyLearningEmbeddingUpdates(shardType, updates); err != nil {
			logging.Get(logging.CategoryStore).Warn("Learning embedding update failed for %s: %v", shardType, err)
			continue
		}

		if err := syncLearningVectorIndex(db, updates, expectedDim); err != nil {
			logging.Get(logging.CategoryStore).Warn("Learning vector index update failed for %s: %v", shardType, err)
		}

		logging.StoreDebug("Reflection learning embedder updated %d learnings for %s (embedded=%d)", len(updates), shardType, embedCount)
	}
}

func (ls *LearningStore) buildLearningEmbeddingUpdates(ctx context.Context, candidates []LearningEmbeddingCandidate, engine embedding.EmbeddingEngine, expectedTask, expectedModel string, expectedDim int, forceEmbed bool) ([]LearningEmbeddingUpdate, int, error) {
	type embedTarget struct {
		idx  int
		text string
	}

	updates := make([]LearningEmbeddingUpdate, 0, len(candidates))
	targets := make([]embedTarget, 0, len(candidates))

	for _, c := range candidates {
		handle := strings.TrimSpace(c.SemanticHandle)
		handleVersion := c.HandleVersion
		handleHash := strings.TrimSpace(c.HandleHash)
		handleUpdated := false

		if handle == "" || handleVersion != learningHandleVersion {
			handle = buildLearningHandle(c.ShardType, c.FactPredicate, c.FactArgs)
			handleVersion = learningHandleVersion
			handleUpdated = true
		}
		if handle != "" {
			computedHash := computeDescriptorHash(handle)
			if handleHash == "" || computedHash != handleHash {
				handleHash = computedHash
				handleUpdated = true
			}
		}

		update := LearningEmbeddingUpdate{
			ID:               c.ID,
			SemanticHandle:   handle,
			HandleVersion:    handleVersion,
			HandleHash:       handleHash,
			Embedding:        c.Embedding,
			EmbeddingModelID: c.EmbeddingModelID,
			EmbeddingDim:     c.EmbeddingDim,
			EmbeddingTask:    c.EmbeddingTask,
		}

		needEmbed := forceEmbed || handleUpdated || len(c.Embedding) == 0 || c.EmbeddingModelID != expectedModel || c.EmbeddingDim != expectedDim || c.EmbeddingTask != expectedTask
		if needEmbed && handle != "" {
			update.Embedding = nil
			update.EmbeddingModelID = ""
			update.EmbeddingDim = 0
			update.EmbeddingTask = ""
			targets = append(targets, embedTarget{idx: len(updates), text: handle})
		}

		updates = append(updates, update)
	}

	embedded := 0
	if len(targets) == 0 {
		return updates, embedded, nil
	}

	texts := make([]string, len(targets))
	for i, target := range targets {
		texts[i] = target.text
	}
	vecs := embedReflectionTargets(ctx, engine, expectedTask, texts)
	for i, target := range targets {
		if i >= len(vecs) {
			break
		}
		vec := vecs[i]
		if len(vec) == 0 {
			continue
		}
		updates[target.idx].Embedding = encodeFloat32Slice(vec)
		updates[target.idx].EmbeddingModelID = expectedModel
		updates[target.idx].EmbeddingDim = len(vec)
		updates[target.idx].EmbeddingTask = expectedTask
		embedded++
	}

	return updates, embedded, nil
}

// The learning ANN index is versioned: every learnings_vec row carries the
// inputs that produced its bytes -- the embedding model, the task and the
// semantic handle's hash -- and recall ranks a row only while they equal the
// canonical learnings row's (recallLearningsInShard). Until 2026-10-30 a row
// carried only its learning id, so when a canonical row was re-embedded (new
// model, new handle) and the index sync after it failed, recall ranked the
// old bytes under the new metadata: a vector from one space scored as the
// other's. A stale row now matches nothing until the next sync replaces it.

// learningVecSchema is the versioned index table for vectors of dim.
func learningVecSchema(dim int) string {
	return fmt.Sprintf("CREATE VIRTUAL TABLE learnings_vec USING vec0(embedding float[%d], learning_id INTEGER, embedding_model_id TEXT, embedding_task TEXT, handle_hash TEXT)", dim)
}

// learningVecVersioned reports whether the existing index carries all of the
// version columns used by recall. Inspect columns rather than DDL substrings:
// a partial schema with handle_hash alone cannot support the versioned join.
func learningVecVersioned(db *sql.DB) (bool, error) {
	columns, err := migrationTableColumns(db, "learnings_vec")
	if err != nil {
		return false, fmt.Errorf("inspect learning vector index columns: %w", err)
	}
	return columns["embedding_model_id"] && columns["embedding_task"] && columns["handle_hash"], nil
}

func syncLearningVectorIndex(db *sql.DB, updates []LearningEmbeddingUpdate, dim int) error {
	if db == nil || dim <= 0 {
		return nil
	}
	if err := ensureLearningVecTable(db, dim); err != nil {
		return err
	}

	tx, err := db.Begin()
	if err != nil {
		return err
	}
	deleteStmt, err := tx.Prepare("DELETE FROM learnings_vec WHERE learning_id = ?")
	if err != nil {
		_ = tx.Rollback()
		return err
	}
	insertStmt, err := tx.Prepare("INSERT INTO learnings_vec (learning_id, embedding, embedding_model_id, embedding_task, handle_hash) VALUES (?, ?, ?, ?, ?)")
	if err != nil {
		_ = deleteStmt.Close()
		_ = tx.Rollback()
		return err
	}

	for _, update := range updates {
		if _, err := deleteStmt.Exec(update.ID); err != nil {
			_ = tx.Rollback()
			_ = deleteStmt.Close()
			_ = insertStmt.Close()
			return err
		}
		if len(update.Embedding) == 0 {
			continue
		}
		if _, err := insertStmt.Exec(update.ID, update.Embedding, update.EmbeddingModelID, update.EmbeddingTask, update.HandleHash); err != nil {
			_ = tx.Rollback()
			_ = deleteStmt.Close()
			_ = insertStmt.Close()
			return err
		}
	}

	_ = deleteStmt.Close()
	_ = insertStmt.Close()
	return tx.Commit()
}

// ensureLearningVecTable creates the versioned index when it is missing, and
// rebuilds an unversioned one from the canonical rows: their bytes and the
// metadata stored with them agree by construction, which the old index's
// rows cannot be shown to.
func ensureLearningVecTable(db *sql.DB, dim int) error {
	if db == nil {
		return fmt.Errorf("no database")
	}
	// Create-only-if-missing: the old drop-on-every-sync wiped the learning
	// ANN index on each reflection cycle and each force batch. See
	// ensureTraceVecTable; model switches rebuild explicitly instead.
	if tableExists(db, "learnings_vec") {
		versioned, err := learningVecVersioned(db)
		if err != nil || versioned {
			return err
		}
		return rebuildLearningVecFromCanonical(db, dim)
	}
	_, err := db.Exec(learningVecSchema(dim))
	return err
}

// rebuildLearningVecFromCanonical replaces the index with one built from the
// learnings rows that hold an embedding of dim, each stamped with its own
// row's metadata. A row whose bytes do not fit dim is left out of the index
// (it is re-embedded by the next reflection pass), not guessed into it.
func rebuildLearningVecFromCanonical(db *sql.DB, dim int) error {
	if err := rebuildLearningVecTable(db, dim); err != nil {
		return err
	}
	rows, err := db.Query(`SELECT id, embedding, COALESCE(embedding_model_id, ''), COALESCE(embedding_task, ''), COALESCE(handle_hash, '')
		FROM learnings WHERE embedding IS NOT NULL AND length(embedding) > 0 AND embedding_dim = ?`, dim)
	if err != nil {
		return fmt.Errorf("read canonical learning vectors: %w", err)
	}
	var updates []LearningEmbeddingUpdate
	for rows.Next() {
		var u LearningEmbeddingUpdate
		if err := rows.Scan(&u.ID, &u.Embedding, &u.EmbeddingModelID, &u.EmbeddingTask, &u.HandleHash); err != nil {
			rows.Close()
			return fmt.Errorf("read canonical learning vectors: %w", err)
		}
		updates = append(updates, u)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read canonical learning vectors: %w", err)
	}
	logging.Store("learnings_vec rebuilt as a versioned index from %d canonical row(s)", len(updates))
	return syncLearningVectorIndex(db, updates, dim)
}

// rebuildLearningVecTable drops and recreates the learning ANN index. Only
// the force re-embed flow and the versioning migration call this; the
// incremental sync must never drop.
func rebuildLearningVecTable(db *sql.DB, dim int) error {
	if db == nil {
		return fmt.Errorf("no database")
	}
	if _, err := db.Exec("DROP TABLE IF EXISTS learnings_vec"); err != nil {
		return err
	}
	_, err := db.Exec(learningVecSchema(dim))
	return err
}
