// Package prompt - SQLite persistence for prompt atoms (AtomLoader).
// Agent prompts.yaml reach their knowledge DBs through prompt/sync.AgentSynchronizer,
// which parses with AtomLoader.ParseYAML and writes with AtomLoader.ReplaceAtoms.
package prompt

import (
	"context"
	"database/sql"
	"encoding/binary"
	"fmt"
	"math"
	"path/filepath"
	"regexp"
	"strings"

	"codenerd/internal/embedding"
	"codenerd/internal/logging"
	"codenerd/internal/sqlitepath"
	"codenerd/internal/sqlpragmas"

	_ "github.com/mattn/go-sqlite3"
)

var identifierRegexp = regexp.MustCompile("[^a-zA-Z0-9_]+")

// AtomLoader handles runtime loading and persistence of prompt atoms.
type AtomLoader struct {
	embeddingEngine embedding.EmbeddingEngine
	embeddingDims   int
}

// NewAtomLoader creates a new atom loader with optional embedding support.
// If embeddingEngine is nil, atoms will be stored without embeddings.
func NewAtomLoader(embeddingEngine embedding.EmbeddingEngine) *AtomLoader {
	dims := 0
	if embeddingEngine != nil {
		dims = embeddingEngine.Dimensions()
	}
	return &AtomLoader{
		embeddingEngine: embeddingEngine,
		embeddingDims:   dims,
	}
}

// EmbeddingEngine exposes the engine atoms are embedded with so the agent
// synchronizer can backfill knowledge vectors with the same engine.
func (l *AtomLoader) EmbeddingEngine() embedding.EmbeddingEngine {
	if l == nil {
		return nil
	}
	return l.embeddingEngine
}

// EnsureSchema creates the prompt_atoms table and atom_context_tags table.
func (l *AtomLoader) EnsureSchema(ctx context.Context, db *sql.DB) error {
	// Step 1: Create tables WITHOUT indexes first (so we can run migrations)
	tableSchema := `
		CREATE TABLE IF NOT EXISTS prompt_atoms (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			atom_id TEXT NOT NULL UNIQUE,
			version INTEGER DEFAULT 1,
			content TEXT NOT NULL,
			token_count INTEGER NOT NULL,
			content_hash TEXT NOT NULL,

			-- Polymorphism
			description TEXT,
			content_concise TEXT,
			content_min TEXT,

			-- Classification
			category TEXT NOT NULL,
			subcategory TEXT,

			-- Composition
			importance INTEGER, -- Jev level 1..5; NULL is unscored (importance.go)
			is_mandatory BOOLEAN DEFAULT FALSE,
			is_exclusive TEXT,
			depends_on TEXT,
			conflicts_with TEXT,

			-- Embeddings
			embedding BLOB,
			embedding_task TEXT DEFAULT 'RETRIEVAL_DOCUMENT',
			embedding_model TEXT,

			-- Metadata
			source_file TEXT,
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP
		);

		CREATE TABLE IF NOT EXISTS atom_context_tags (
			atom_id TEXT NOT NULL,
			dimension TEXT NOT NULL,
			tag TEXT NOT NULL,
			is_exclusion BOOLEAN DEFAULT FALSE,
			PRIMARY KEY (atom_id, dimension, tag),
			FOREIGN KEY(atom_id) REFERENCES prompt_atoms(atom_id) ON DELETE CASCADE
		);
	`

	if _, err := db.Exec(tableSchema); err != nil {
		return fmt.Errorf("failed to create prompt tables: %w", err)
	}

	// Step 2: Run schema migrations BEFORE creating indexes
	// This ensures columns exist before we try to index them
	cols := []string{"description", "content_concise", "content_min", "embedding_model"}
	for _, col := range cols {
		// Check if column exists by querying pragma
		var exists bool
		rows, err := db.Query("PRAGMA table_info(prompt_atoms)")
		if err != nil {
			logging.Get(logging.CategoryStore).Warn("Failed to query table info: %v", err)
			continue
		}
		for rows.Next() {
			var cid int
			var name, ctype string
			var notnull, pk int
			var dfltValue any
			if err := rows.Scan(&cid, &name, &ctype, &notnull, &dfltValue, &pk); err != nil {
				continue
			}
			if name == col {
				exists = true
				break
			}
		}
		rows.Close()

		if !exists {
			// Column missing, add it safely
			// Validate the column name to prevent SQL injection in DDL statement
			if !isValidIdentifier(col) {
				logging.Get(logging.CategoryStore).Warn("Invalid column name %s, skipping", col)
				continue
			}
			if _, err := db.Exec(fmt.Sprintf("ALTER TABLE prompt_atoms ADD COLUMN \"%s\" TEXT", col)); err != nil {
				logging.Get(logging.CategoryStore).Warn("Failed to add column %s: %v", col, err)
			} else {
				logging.Get(logging.CategoryStore).Info("Added missing column %s to prompt_atoms", col)
			}
		}
	}

	if err := migrateImportanceColumn(ctx, db); err != nil {
		return err
	}

	// Step 3: Create indexes AFTER migrations (columns now exist)
	indexSchema := `
		CREATE INDEX IF NOT EXISTS idx_atoms_category ON prompt_atoms(category);
		CREATE INDEX IF NOT EXISTS idx_atoms_description ON prompt_atoms(description);
		CREATE INDEX IF NOT EXISTS idx_tags_lookup ON atom_context_tags(dimension, tag);
	`

	if _, err := db.Exec(indexSchema); err != nil {
		return fmt.Errorf("failed to create indexes: %w", err)
	}

	return nil
}

// ParseYAML parses a YAML file containing prompt atom definitions.
func (l *AtomLoader) ParseYAML(path string) ([]*PromptAtom, error) {
	parsed, migrations, err := ParsePromptAtomFile(path)
	if err != nil {
		return nil, err
	}
	return loadedYAMLAtoms(path, parsed, migrations), nil
}

// ParseYAMLData parses a caller-owned file snapshot and resolves content files
// through the supplied reader, so source identity can track exactly what was read.
func (l *AtomLoader) ParseYAMLData(path string, data []byte, readContent AtomContentReader) ([]*PromptAtom, error) {
	parsed, migrations, err := ParsePromptAtomYAML(data, path, readContent)
	if err != nil {
		return nil, err
	}
	return loadedYAMLAtoms(path, parsed, migrations), nil
}

func loadedYAMLAtoms(path string, parsed []ParsedPromptAtom, migrations []AtomSchemaMigration) []*PromptAtom {
	logAtomMigrations(migrations)
	atoms := make([]*PromptAtom, 0, len(parsed))
	source := AtomSourceFile(path)
	for _, record := range parsed {
		record.Atom.SourceFile = source
		atoms = append(atoms, record.Atom)
	}
	return atoms
}

// AtomSourceFile is how a loaded file is recorded in prompt_atoms.source_file:
// slash-separated and, for a file under a workspace's .nerd directory,
// from ".nerd/" on, so the row does not carry the machine's checkout path.
func AtomSourceFile(path string) string {
	slash := filepath.ToSlash(path)
	if i := strings.LastIndex(slash, "/.nerd/"); i >= 0 {
		return slash[i+1:]
	}
	return slash
}

func logAtomMigrations(migrations []AtomSchemaMigration) {
	for _, migration := range migrations {
		logging.Get(logging.CategoryStore).Warn(
			"Prompt atom %s used compatibility migration %s: %s",
			migration.AtomID,
			migration.Code,
			migration.Message,
		)
	}
}

// StoreAtom stores a prompt atom in the database with optional embedding.
func (l *AtomLoader) StoreAtom(ctx context.Context, db *sql.DB, atom *PromptAtom) error {
	return l.storeAtoms(ctx, db, []*PromptAtom{atom})
}

// storeAtoms embeds what changed, then upserts every atom in one
// transaction: one commit per call instead of one per atom.
func (l *AtomLoader) storeAtoms(ctx context.Context, db *sql.DB, atoms []*PromptAtom) error {
	vecs := make([]atomVector, len(atoms))
	for i, atom := range atoms {
		vecs[i] = l.embedAtom(ctx, db, atom)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	for i, atom := range atoms {
		if err := l.writeAtomTx(ctx, tx, atom, vecs[i]); err != nil {
			return fmt.Errorf("store atom %s: %w", atom.ID, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit failed: %w", err)
	}

	return nil
}

// ReplaceAtoms stores the provided prompt atoms transactionally after pruning the
// existing prompt atom set in the target database.
func (l *AtomLoader) ReplaceAtoms(ctx context.Context, db *sql.DB, atoms []*PromptAtom) error {
	return l.ReplaceAtomsWithMetadata(ctx, db, atoms, nil)
}

// ReplaceAtomsWithMetadata lets a corpus owner publish its source metadata in
// the same transaction. The callback must use the supplied transaction.
func (l *AtomLoader) ReplaceAtomsWithMetadata(ctx context.Context, db *sql.DB, atoms []*PromptAtom, writeMetadata func(*sql.Tx) error) error {
	// 1. Process Embeddings BEFORE starting the transaction
	// This prevents holding open database transactions while waiting on network I/O
	var embeddings [][]float32
	var taskType string

	if l.embeddingEngine != nil && len(atoms) > 0 {
		textsToEmbed := make([]string, len(atoms))
		for i, atom := range atoms {
			text := atom.Description
			if text == "" {
				text = atom.Content
			}
			textsToEmbed[i] = text
		}

		taskType = embedding.SelectTaskType(embedding.ContentTypePromptAtom, false)
		var err error

		if batchAware, ok := l.embeddingEngine.(embedding.TaskTypeBatchAwareEngine); ok && taskType != "" {
			embeddings, err = batchAware.EmbedBatchWithTask(ctx, textsToEmbed, taskType)
		} else if taskAware, ok := l.embeddingEngine.(embedding.TaskTypeAwareEngine); ok && taskType != "" {
			embeddings = make([][]float32, len(textsToEmbed))
			for i, text := range textsToEmbed {
				vec, embedErr := taskAware.EmbedWithTask(ctx, text, taskType)
				if embedErr != nil {
					logging.Get(logging.CategoryStore).Warn("Failed to embed atom %d: %v", i, embedErr)
				} else {
					embeddings[i] = vec
				}
			}
		} else {
			embeddings, err = l.embeddingEngine.EmbedBatch(ctx, textsToEmbed)
		}

		if err == nil && len(embeddings) != len(atoms) {
			err = fmt.Errorf("got %d vectors for %d atoms", len(embeddings), len(atoms))
		}
		if err != nil {
			logging.Get(logging.CategoryStore).Warn("Failed to generate batch embeddings: %v", err)
			embeddings = make([][]float32, len(atoms)) // Fallback to empty embeddings
		}
	} else {
		embeddings = make([][]float32, len(atoms))
	}

	// 2. Start Transaction
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, "DELETE FROM atom_context_tags"); err != nil {
		return fmt.Errorf("clear tags failed: %w", err)
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM prompt_atoms"); err != nil {
		return fmt.Errorf("clear atoms failed: %w", err)
	}

	// 3. Batch Insert using SQLite Multi-row Insert (Chunking)
	// SQLite maximum variables per query is 32766, but 999 is safer for older versions.
	// We have 17 columns per atom insert. So max chunk size is 999 / 17 = 58 (55 x 17 = 935 stays under 999)
	chunkSize := 55
	for i := 0; i < len(atoms); i += chunkSize {
		end := min(i+chunkSize, len(atoms))
		chunk := atoms[i:end]
		chunkEmbeds := embeddings[i:end]

		// Build the query
		query := "INSERT INTO prompt_atoms (atom_id, version, content, token_count, content_hash, description, content_concise, content_min, category, subcategory, importance, is_mandatory, is_exclusive, embedding, embedding_task, embedding_model, source_file) VALUES "
		var vals []any
		var placeholders []string

		for j, atom := range chunk {
			placeholders = append(placeholders, "(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)")

			var embeddingBlob []byte
			if len(chunkEmbeds[j]) > 0 {
				embeddingBlob = encodeFloat32Slice(chunkEmbeds[j])
			}

			var etask *string
			if len(embeddingBlob) > 0 && taskType != "" {
				etask = &taskType
			}

			var emodel any
			if len(embeddingBlob) > 0 && l.embeddingEngine != nil {
				emodel = nullableString(l.embeddingEngine.Name())
			}

			vals = append(vals,
				atom.ID, atom.Version, atom.Content, atom.TokenCount, atom.ContentHash,
				nullableString(atom.Description), nullableString(atom.ContentConcise), nullableString(atom.ContentMin),
				string(atom.Category), nullableString(atom.Subcategory),
				importanceColumn(atom.Importance), atom.IsMandatory, nullableString(atom.IsExclusive),
				embeddingBlob, etask, emodel, nullableString(atom.SourceFile),
			)
		}

		query += strings.Join(placeholders, ",")

		if _, err := tx.ExecContext(ctx, query, vals...); err != nil {
			return fmt.Errorf("batch insert chunk failed: %w", err)
		}
	}

	// 4. Batch Insert Context Tags
	// We will chunk tags insertion similarly. Tag table has 3 columns (atom_id, dimension, tag)
	// Max chunk size = 999 / 3 = 333
	tagChunkSize := 300
	var tagVals []any
	var tagPlaceholders []string

	flushTags := func() error {
		if len(tagVals) == 0 {
			return nil
		}
		query := "INSERT INTO atom_context_tags (atom_id, dimension, tag) VALUES " + strings.Join(tagPlaceholders, ",")
		if _, err := tx.ExecContext(ctx, query, tagVals...); err != nil {
			return err
		}
		tagVals = tagVals[:0]
		tagPlaceholders = tagPlaceholders[:0]
		return nil
	}

	for _, atom := range atoms {
		// Helper to queue tag
		queueTag := func(dim, tag string) error {
			tagVals = append(tagVals, atom.ID, dim, tag)
			tagPlaceholders = append(tagPlaceholders, "(?, ?, ?)")

			if len(tagPlaceholders) >= tagChunkSize {
				return flushTags()
			}
			return nil
		}

		for _, tag := range atom.ContextTags() {
			if err := queueTag(tag.Dimension, tag.Tag); err != nil {
				return err
			}
		}
	}

	if err := flushTags(); err != nil {
		return fmt.Errorf("batch insert tags failed: %w", err)
	}
	if writeMetadata != nil {
		if err := writeMetadata(tx); err != nil {
			return fmt.Errorf("write atom metadata: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit failed: %w", err)
	}
	return nil
}

// atomVector is an atom's embedding as stored: the vector and its task.
type atomVector struct {
	blob []byte
	task string
}

// embedAtom returns atom's embedding: the one db already stores when it
// embeds the same text with the same model and task, else a fresh one. It
// reads db and the network and writes nothing, so no transaction is held
// open across an embedding call.
func (l *AtomLoader) embedAtom(ctx context.Context, db rowQuerier, atom *PromptAtom) atomVector {
	var embeddingBlob []byte
	var embeddingTask string

	// Embed DESCRIPTION if available, otherwise CONTENT
	textToEmbed := atom.Description
	if textToEmbed == "" {
		textToEmbed = atom.Content
	}

	if l.embeddingEngine != nil {
		taskType := embedding.SelectTaskType(embedding.ContentTypePromptAtom, false)
		if blob, ok := storedAtomEmbedding(ctx, db, atom.ID, textToEmbed, taskType, l.embeddingEngine.Name()); ok {
			// The stored vector embeds this same text with this same model
			// and task: re-embedding unchanged atoms was ~9.6 s of a rewrite
			// (measured 2026-10-29, ~1,000 atoms at ~9 ms each).
			embeddingBlob, embeddingTask = blob, taskType
		} else {
			var embeddingVec []float32
			var err error
			if taskAware, ok := l.embeddingEngine.(embedding.TaskTypeAwareEngine); ok && taskType != "" {
				embeddingVec, err = taskAware.EmbedWithTask(ctx, textToEmbed, taskType)
			} else {
				embeddingVec, err = l.embeddingEngine.Embed(ctx, textToEmbed)
			}
			if err != nil {
				logging.Get(logging.CategoryStore).Warn("Failed to generate embedding for atom %s: %v", atom.ID, err)
				// Continue without embedding
			} else {
				embeddingBlob = encodeFloat32Slice(embeddingVec)
				embeddingTask = taskType
			}
		}
	}
	return atomVector{blob: embeddingBlob, task: embeddingTask}
}

// writeAtomTx upserts one atom row, with its embedding, and its context tags.
func (l *AtomLoader) writeAtomTx(ctx context.Context, tx *sql.Tx, atom *PromptAtom, vec atomVector) error {
	embeddingBlob, embeddingTask := vec.blob, vec.task
	var embeddingModel any
	if len(embeddingBlob) > 0 && l.embeddingEngine != nil {
		embeddingModel = nullableString(l.embeddingEngine.Name())
	}

	// 1. Upsert Atom (Base Fields Only)
	_, err := tx.ExecContext(ctx, `
		INSERT INTO prompt_atoms (
			atom_id, version, content, token_count, content_hash,
			description, content_concise, content_min,
			category, subcategory,
			importance, is_mandatory, is_exclusive,
			embedding, embedding_task, embedding_model, source_file
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(atom_id) DO UPDATE SET
			version = excluded.version,
			content = excluded.content,
			token_count = excluded.token_count,
			content_hash = excluded.content_hash,
			description = excluded.description,
			content_concise = excluded.content_concise,
			content_min = excluded.content_min,
			category = excluded.category,
			subcategory = excluded.subcategory,
			importance = excluded.importance,
			is_mandatory = excluded.is_mandatory,
			is_exclusive = excluded.is_exclusive,
			embedding = excluded.embedding,
			embedding_task = excluded.embedding_task,
			embedding_model = excluded.embedding_model,
			source_file = excluded.source_file`,
		atom.ID, atom.Version, atom.Content, atom.TokenCount, atom.ContentHash,
		nullableString(atom.Description), nullableString(atom.ContentConcise), nullableString(atom.ContentMin),
		string(atom.Category), nullableString(atom.Subcategory),
		importanceColumn(atom.Importance), atom.IsMandatory, nullableString(atom.IsExclusive),
		embeddingBlob, nullableString(embeddingTask), embeddingModel, nullableString(atom.SourceFile),
	)
	if err != nil {
		return fmt.Errorf("upsert atom failed: %w", err)
	}

	// 2. Update Context Tags (Delete + Insert)
	if _, err := tx.ExecContext(ctx, "DELETE FROM atom_context_tags WHERE atom_id = ?", atom.ID); err != nil {
		return fmt.Errorf("clear tags failed: %w", err)
	}

	if err := insertContextTagsBatch(ctx, tx, []*PromptAtom{atom}); err != nil {
		return fmt.Errorf("failed to insert context tags: %w", err)
	}
	return nil
}

// rowQuerier is a database or a transaction.
type rowQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// storedAtomEmbedding returns the embedding already stored for atomID when it
// embeds exactly text (the atom's description, else its content) with the
// given task and model. An atom whose embedded text, model or task changed,
// or that has no vector yet, is embedded again.
func storedAtomEmbedding(ctx context.Context, db rowQuerier, atomID, text, taskType, model string) ([]byte, bool) {
	var content string
	var description, task, storedModel sql.NullString
	var blob []byte
	err := db.QueryRowContext(ctx,
		`SELECT content, description, embedding, embedding_task, embedding_model FROM prompt_atoms WHERE atom_id = ?`,
		atomID).Scan(&content, &description, &blob, &task, &storedModel)
	if err != nil || len(blob) == 0 {
		return nil, false
	}
	embedded := description.String
	if embedded == "" {
		embedded = content
	}
	if embedded != text || task.String != taskType || storedModel.String != model {
		return nil, false
	}
	return blob, true
}

// ============================================================================
// JIT COMPILER INTEGRATION
// ============================================================================

// RegisterAgentDBWithJIT opens an agent's knowledge database and registers it with a JIT prompt compiler.
// This installs an owner registration for the compiler lifetime, or until the
// registry explicitly replaces it or calls UnregisterShardDB. Temporary executions
// use CreateJITDBRegistrar to borrow it.
//
// Parameters:
//   - compiler: The JIT prompt compiler to register the DB with
//   - agentName: The name of the agent (used as shard ID for the compiler)
//   - dbPath: Full path to the agent's knowledge database (.nerd/shards/{name}_knowledge.db)
//
// Returns error if the DB cannot be opened or registered.
func RegisterAgentDBWithJIT(compiler *JITPromptCompiler, agentName, dbPath string) error {
	if compiler == nil {
		return fmt.Errorf("JIT compiler is nil")
	}

	// Open the database connection
	dsn, err := sqlitepath.LiveURI(dbPath, "", true)
	if err != nil {
		return fmt.Errorf("failed to open agent knowledge database %s: %w", dbPath, err)
	}
	db, err := sql.Open("sqlite3", dsn)
	if err != nil {
		return fmt.Errorf("failed to open agent knowledge database %s: %w", dbPath, err)
	}
	sqlpragmas.ApplyDefaultPragmas(db, sqlpragmas.ProfileHot)

	// Verify the connection is valid
	if pingErr := db.Ping(); pingErr != nil {
		db.Close()
		return fmt.Errorf("failed to ping agent knowledge database %s: %w", dbPath, pingErr)
	}

	// Register with the JIT compiler
	if err := compiler.RegisterShardDB(agentName, db); err != nil {
		return err
	}

	logging.Get(logging.CategoryStore).Info("Registered agent DB with JIT compiler: %s -> %s", agentName, dbPath)
	return nil
}

// CreateJITDBRegistrar returns the scoped acquisition callback used by ShardManager.
// Existing owner registrations are borrowed without opening or replacing a pool.
func CreateJITDBRegistrar(compiler *JITPromptCompiler) func(agentName, dbPath string) (func(), error) {
	return func(agentName, dbPath string) (func(), error) {
		if compiler == nil {
			return nil, fmt.Errorf("JIT compiler is nil")
		}
		return compiler.AcquireShardDB(agentName, dbPath)
	}
}

// ============================================================================
// UTILITY FUNCTIONS
// ============================================================================

// encodeFloat32Slice converts a float32 slice to bytes (little-endian).
func encodeFloat32Slice(vec []float32) []byte {
	buf := make([]byte, len(vec)*4)
	for i, v := range vec {
		binary.LittleEndian.PutUint32(buf[i*4:], math.Float32bits(v))
	}
	return buf
}

// nullableString returns nil for empty strings, otherwise the string.
func nullableString(s string) any {
	if s == "" {
		return nil
	}
	return s
}
