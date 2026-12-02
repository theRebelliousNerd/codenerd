// Package main implements the prompt builder tool for creating a baked-in prompt corpus
// database for JIT prompt compilation. It parses YAML atom definitions from
// internal/prompt/atoms/ (or a custom -input path) and optionally generates embeddings
// for semantic search during prompt assembly.
//
// Usage: go run ./cmd/tools/prompt_builder
//
// Build with sqlite-vec support:
//
//	$env:CGO_CFLAGS="-IC:/CodeProjects/codeNERD/sqlite_headers"; go run -tags=sqlite_vec ./cmd/tools/prompt_builder
package main

import (
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"codenerd/cmd/tools/internal/corpusoutput"
	"codenerd/internal/embedding"
	"codenerd/internal/prompt"
	"codenerd/internal/sqlpragmas"
	"codenerd/internal/store"

	_ "github.com/mattn/go-sqlite3"
)

const (
	// batchSize for embedding generation
	batchSize = 32

	// embedding dimensions for gemini-embedding-001
	embeddingDimensions = 3072
)

func main() {
	inputDir := flag.String("input", "internal/prompt/atoms", "Input directory with YAML atom definitions")
	outputDB := flag.String("output", "internal/core/defaults/prompt_corpus.db", "Output SQLite database")
	skipEmbeddings := flag.Bool("skip-embeddings", false, "Skip embedding generation (faster for testing)")
	reconcileEmbedded := flag.Bool("reconcile-embedded", false, "Reconcile an existing corpus with compiled canonical atoms without generating embeddings")
	scoreImportance := flag.Bool("score-importance", false, "Ask Jev the importance Score for every embedded atom the ledger does not cover, and write the ledger")
	importanceLedger := flag.String("importance-ledger", "internal/prompt/atom_importance.json", "Importance ledger to update with -score-importance")
	configPath := flag.String("config", ".nerd/config.json", "codeNERD config holding the typesafe section (-score-importance)")
	rescoreAll := flag.Bool("rescore-all", false, "With -score-importance, score every atom, not only the uncovered ones")
	auditAtomicity := flag.String("audit-atomicity", "", "Ask Jev how atomic and concise every embedded atom is, compare each with its embedding neighbours, and write the report to this path")
	flag.Parse()

	modeCount := 0
	for _, on := range []bool{*auditAtomicity != "", *scoreImportance, *reconcileEmbedded} {
		if on {
			modeCount++
		}
	}
	if modeCount > 1 || (*rescoreAll && !*scoreImportance) || flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "ERROR: choose one builder mode and use -rescore-all only with -score-importance")
		os.Exit(2)
	}

	fmt.Println("=================================================")
	fmt.Println("  PROMPT BUILDER - JIT Prompt Corpus DB")
	fmt.Println("=================================================")
	fmt.Println()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()

	if *auditAtomicity != "" {
		if err := runAuditAtomicity(ctx, *configPath, *auditAtomicity); err != nil {
			fmt.Printf("ERROR: atomicity audit: %v\n", err)
			os.Exit(1)
		}
		return
	}

	if *scoreImportance {
		if err := runScoreImportance(ctx, *configPath, *importanceLedger, *rescoreAll); err != nil {
			fmt.Printf("ERROR: importance scoring: %v\n", err)
			os.Exit(1)
		}
		return
	}

	if *reconcileEmbedded {
		counts, err := reconcileEmbeddedSeed(ctx, *inputDir, *outputDB)
		if err != nil {
			fmt.Printf("ERROR: Failed to reconcile embedded corpus: %v\n", err)
			os.Exit(1)
		}
		if err := json.NewEncoder(os.Stdout).Encode(counts); err != nil {
			fmt.Fprintf(os.Stderr, "ERROR: Failed to report reconciliation: %v\n", err)
			os.Exit(1)
		}
		return
	}

	// Step 3: Parse all YAML files and extract atom definitions
	atoms, err := extractAtomDefinitions(*inputDir)
	if err != nil {
		fmt.Printf("ERROR: Failed to extract atom definitions: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("[OK] Extracted %d atom definitions\n", len(atoms))

	// Step 1: Get API key (unless skipping embeddings)
	var engine embedding.EmbeddingEngine
	if !*skipEmbeddings {
		apiKey := getAPIKey()
		if apiKey == "" {
			fmt.Println("ERROR: No API key found")
			fmt.Println("Set GEMINI_API_KEY environment variable or configure .nerd/config.json")
			fmt.Println("Or use -skip-embeddings for testing without embeddings")
			os.Exit(1)
		}
		fmt.Printf("[OK] API key found (length=%d)\n", len(apiKey))

		// Step 2: Create embedding engine
		var err error
		engine, err = createEmbeddingEngine(apiKey)
		if err != nil {
			fmt.Printf("ERROR: Failed to create embedding engine: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("[OK] Embedding engine created: %s (dimensions=%d)\n", engine.Name(), engine.Dimensions())
	} else {
		fmt.Println("[SKIP] Embedding generation disabled")
	}

	if err := buildPromptCorpus(ctx, *outputDB, engine, atoms, *skipEmbeddings); err != nil {
		fmt.Printf("ERROR: Failed to build prompt corpus: %v\n", err)
		os.Exit(1)
	}

	if info, err := os.Stat(*outputDB); err == nil {
		fmt.Printf("  Database size: %.2f MB\n", float64(info.Size())/(1024*1024))
	}
	fmt.Println()
	fmt.Println("=================================================")
	fmt.Println("  PROMPT CORPUS BUILD COMPLETE")
	fmt.Println("=================================================")
}

func buildPromptCorpus(ctx context.Context, path string, engine embedding.EmbeddingEngine, atoms []*prompt.PromptAtom, skipEmbeddings bool) error {
	if len(atoms) == 0 {
		return fmt.Errorf("no atoms extracted")
	}
	if !skipEmbeddings && engine == nil {
		return fmt.Errorf("embedding engine is required")
	}
	return corpusoutput.BuildSQLite(ctx, path, createDatabase, func(db *sql.DB) error {
		if err := generateAndStoreAtoms(ctx, engine, db, atoms, skipEmbeddings); err != nil {
			return err
		}
		printSummary(db)
		return nil
	})
}

func reconcileEmbeddedSeed(ctx context.Context, inputDir, outputPath string) (prompt.ReconcileCounts, error) {
	if filepath.Clean(inputDir) != filepath.FromSlash("internal/prompt/atoms") {
		return prompt.ReconcileCounts{}, fmt.Errorf("-reconcile-embedded uses compiled canonical atoms and conflicts with custom -input %q", inputDir)
	}
	var counts prompt.ReconcileCounts
	if err := corpusoutput.Publish(ctx, outputPath, func(stage string) error {
		if err := copyPromptSeed(outputPath, stage); err != nil {
			return err
		}
		var err error
		counts, err = reconcilePromptSeed(ctx, stage, nil)
		return err
	}); err != nil {
		return prompt.ReconcileCounts{}, err
	}
	return counts, nil
}

// The seed is an offline artifact, with no live writer or SQLite sidecars.
func copyPromptSeed(source, stage string) error {
	from, err := os.Open(source)
	if err != nil {
		return fmt.Errorf("existing corpus required: %w", err)
	}
	defer from.Close()
	to, err := os.Create(stage)
	if err != nil {
		return err
	}
	_, err = io.Copy(to, from)
	return errors.Join(err, to.Close())
}

func reconcilePromptSeed(ctx context.Context, outputPath string, atoms []*prompt.PromptAtom) (counts prompt.ReconcileCounts, outcome error) {
	if err := ctx.Err(); err != nil {
		return counts, err
	}
	info, err := os.Stat(outputPath)
	if err != nil {
		return counts, fmt.Errorf("existing corpus required: %w", err)
	}
	if !info.Mode().IsRegular() {
		return counts, fmt.Errorf("existing corpus must be a regular file: %s", outputPath)
	}
	absolutePath, err := filepath.Abs(outputPath)
	if err != nil {
		return counts, fmt.Errorf("resolve corpus path: %w", err)
	}
	databasePath := filepath.ToSlash(absolutePath)
	if !strings.HasPrefix(databasePath, "/") {
		databasePath = "/" + databasePath
	}
	databaseURL := url.URL{Scheme: "file", Path: databasePath}
	parameters := url.Values{"mode": {"rw"}, "_foreign_keys": {"on"}}
	databaseURL.RawQuery = parameters.Encode()
	database, err := sql.Open("sqlite3", databaseURL.String())
	if err != nil {
		return counts, fmt.Errorf("open existing corpus: %w", err)
	}
	database.SetMaxOpenConns(1)
	defer func() {
		if closeErr := database.Close(); closeErr != nil {
			outcome = errors.Join(outcome, fmt.Errorf("close corpus: %w", closeErr))
		}
	}()
	var integrity string
	if err := database.QueryRowContext(ctx, "PRAGMA quick_check").Scan(&integrity); err != nil {
		return counts, fmt.Errorf("validate existing corpus: %w", err)
	}
	if integrity != "ok" {
		return counts, fmt.Errorf("invalid corpus integrity: %s", integrity)
	}
	var corpusTables int
	if err := database.QueryRowContext(ctx, "SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name IN ('prompt_atoms', 'atom_context_tags')").Scan(&corpusTables); err != nil {
		return counts, fmt.Errorf("validate corpus tables: %w", err)
	}
	if corpusTables != 2 {
		return counts, fmt.Errorf("existing database is not a prompt corpus: required tables are missing")
	}
	for _, schemaQuery := range []string{
		"SELECT atom_id, version, content, token_count, content_hash, category, subcategory, is_mandatory, is_exclusive, source_file, embedding, embedding_task, embedding_model FROM prompt_atoms LIMIT 0",
		"SELECT atom_id, dimension, tag, is_exclusion FROM atom_context_tags LIMIT 0",
	} {
		columns, err := database.QueryContext(ctx, schemaQuery)
		if err != nil {
			return counts, fmt.Errorf("invalid corpus schema: %w", err)
		}
		if err := columns.Close(); err != nil {
			return counts, fmt.Errorf("close schema validation: %w", err)
		}
	}
	var uniqueAtomIdentity bool
	if err := database.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM pragma_index_list('prompt_atoms') AS key_index
		WHERE key_index."unique" = 1 AND key_index.partial = 0
		AND (SELECT COUNT(*) FROM pragma_index_info(key_index.name)) = 1
		AND EXISTS (SELECT 1 FROM pragma_index_info(key_index.name) WHERE name = 'atom_id')
	)`).Scan(&uniqueAtomIdentity); err != nil {
		return counts, fmt.Errorf("validate corpus identity: %w", err)
	}
	if !uniqueAtomIdentity {
		return counts, fmt.Errorf("invalid corpus schema: atom_id must have a unique key")
	}
	if err := ctx.Err(); err != nil {
		return counts, err
	}
	sqlpragmas.ApplyDefaultPragmas(database, sqlpragmas.ProfileHot)
	if err := prompt.NewAtomLoader(nil).EnsureSchema(ctx, database); err != nil {
		return counts, fmt.Errorf("ensure corpus schema: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return counts, err
	}
	if atoms == nil {
		counts, err = prompt.ReconcileEmbeddedCorpus(ctx, database)
	} else {
		counts, err = prompt.ReconcilePromptCorpus(ctx, database, atoms)
	}
	if err != nil {
		return counts, err
	}
	// The seed is embedded in every binary: pages freed by dropped vectors and
	// replaced rows are compacted away instead of shipped.
	if _, err := database.ExecContext(ctx, "VACUUM"); err != nil {
		return counts, fmt.Errorf("compact corpus: %w", err)
	}
	return counts, nil
}

// getAPIKey retrieves the Gemini API key from environment or config file.
func getAPIKey() string {
	// First try environment variable
	if key := os.Getenv("GEMINI_API_KEY"); key != "" {
		return key
	}

	// Try to read from .nerd/config.json
	configPaths := []string{
		".nerd/config.json",
		filepath.Join(os.Getenv("HOME"), ".nerd/config.json"),
		filepath.Join(os.Getenv("USERPROFILE"), ".nerd/config.json"),
	}

	for _, path := range configPaths {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}

		// Parse JSON properly (string scanning is too brittle).
		type embeddingCfg struct {
			GenAIAPIKey  string `json:"genai_api_key"`
			GeminiAPIKey string `json:"gemini_api_key"`
		}
		type cfgFile struct {
			GenAIAPIKey  string       `json:"genai_api_key"`
			GeminiAPIKey string       `json:"gemini_api_key"`
			Embedding    embeddingCfg `json:"embedding"`
		}

		var cfg cfgFile
		if err := json.Unmarshal(data, &cfg); err != nil {
			continue
		}

		// Prefer embedding-specific key if present.
		if strings.TrimSpace(cfg.Embedding.GenAIAPIKey) != "" {
			return strings.TrimSpace(cfg.Embedding.GenAIAPIKey)
		}
		if strings.TrimSpace(cfg.Embedding.GeminiAPIKey) != "" {
			return strings.TrimSpace(cfg.Embedding.GeminiAPIKey)
		}

		if strings.TrimSpace(cfg.GenAIAPIKey) != "" {
			return strings.TrimSpace(cfg.GenAIAPIKey)
		}
		if strings.TrimSpace(cfg.GeminiAPIKey) != "" {
			return strings.TrimSpace(cfg.GeminiAPIKey)
		}
	}

	return ""
}

// createEmbeddingEngine creates a GenAI embedding engine configured for document retrieval.
//
// The model comes from GENAI_EMBEDDING_MODEL. It is not defaulted: the corpus
// is only searchable with the model its vectors were built with, so the person
// building it names that model.
func createEmbeddingEngine(apiKey string) (embedding.EmbeddingEngine, error) {
	model := strings.TrimSpace(os.Getenv("GENAI_EMBEDDING_MODEL"))
	if model == "" {
		return nil, fmt.Errorf("set GENAI_EMBEDDING_MODEL to the embedding model this corpus is built with")
	}
	cfg := embedding.Config{
		Provider:    "genai",
		GenAIAPIKey: apiKey,
		GenAIModel:  model,
		TaskType:    "RETRIEVAL_DOCUMENT", // Optimized for document indexing
	}

	return embedding.NewEngine(cfg)
}

// extractAtomDefinitions uses the same strict parser and set validation as JIT.
func extractAtomDefinitions(inputDir string) ([]*prompt.PromptAtom, error) {
	parsed, migrations, err := prompt.ParsePromptAtomDirectory(inputDir)
	if err != nil {
		return nil, err
	}
	if len(parsed) == 0 {
		return nil, fmt.Errorf("no atoms extracted from %s", inputDir)
	}
	for _, migration := range migrations {
		fmt.Printf("  WARNING: atom %s: %s\n", migration.AtomID, migration.Message)
	}
	atoms := make([]*prompt.PromptAtom, 0, len(parsed))
	for _, record := range parsed {
		rel, err := filepath.Rel(inputDir, record.SourcePath)
		if err != nil {
			return nil, err
		}
		record.Atom.SourceFile = filepath.ToSlash(rel)
		atoms = append(atoms, record.Atom)
	}
	return atoms, nil
}

// createDatabase creates the SQLite database with schema.
func createDatabase(outputPath string) (*sql.DB, error) {
	// Ensure directory exists
	dir := filepath.Dir(outputPath)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return nil, fmt.Errorf("failed to create directory: %w", err)
	}

	// Remove existing database
	if err := os.Remove(outputPath); err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("failed to remove existing database: %w", err)
	}

	// Open database
	db, err := sql.Open("sqlite3", outputPath)
	if err != nil {
		return nil, fmt.Errorf("failed to open database: %w", err)
	}
	db.SetMaxOpenConns(1)
	store.ApplyDefaultPragmas(db, store.ProfileBulkBuild)

	// Create schema that matches the runtime loader/compiler expectations.
	schema := `
		CREATE TABLE prompt_atoms (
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
			importance INTEGER, -- Jev level 1..5; NULL is unscored (internal/prompt/importance.go)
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

		CREATE INDEX IF NOT EXISTS idx_atoms_category ON prompt_atoms(category);
		CREATE INDEX IF NOT EXISTS idx_atoms_description ON prompt_atoms(description);
		CREATE INDEX IF NOT EXISTS idx_tags_lookup ON atom_context_tags(dimension, tag);
	`

	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("failed to create schema: %w", err)
	}

	// Try to create sqlite-vec virtual table for vector search
	vecSchema := fmt.Sprintf(`
		CREATE VIRTUAL TABLE IF NOT EXISTS vec_prompt_atoms USING vec0(
			embedding float[%d],
			atom_id TEXT,
			category TEXT,
			importance INTEGER
		);
	`, embeddingDimensions)

	if _, err := db.Exec(vecSchema); err != nil {
		fmt.Printf("  WARNING: sqlite-vec not available, using standard table only: %v\n", err)
		// Continue without vec - the standard table will still work
	} else {
		fmt.Println("  [OK] sqlite-vec virtual table created")
	}

	return db, nil
}

// generateAndStoreAtoms generates embeddings in batches and stores atoms.
func generateAndStoreAtoms(ctx context.Context, engine embedding.EmbeddingEngine, db *sql.DB, atoms []*prompt.PromptAtom, skipEmbeddings bool) error {
	total := len(atoms)
	processed := 0
	ledger, err := prompt.EmbeddedImportanceLedger()
	if err != nil {
		return fmt.Errorf("importance ledger: %w", err)
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("failed to begin transaction: %w", err)
	}
	defer tx.Rollback()

	insertAtomStmt, err := tx.Prepare(`
		INSERT INTO prompt_atoms (
			atom_id, version, content, token_count, content_hash,
			description, content_concise, content_min,
			category, subcategory,
			importance, is_mandatory, is_exclusive,
			embedding, embedding_task, embedding_model, source_file
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`)
	if err != nil {
		return fmt.Errorf("failed to prepare atom insert statement: %w", err)
	}
	defer insertAtomStmt.Close()

	// Check if vec_prompt_atoms exists
	var vecAvailable bool
	row := tx.QueryRowContext(ctx, "SELECT name FROM sqlite_master WHERE type='table' AND name='vec_prompt_atoms'")
	if err := row.Scan(new(string)); err == nil {
		vecAvailable = true
	}

	var vecStmt *sql.Stmt
	if vecAvailable && !skipEmbeddings {
		vecStmt, err = tx.Prepare(`INSERT INTO vec_prompt_atoms (embedding, atom_id, category, importance) VALUES (?, ?, ?, ?)`)
		if err != nil {
			return fmt.Errorf("prepare vec_prompt_atoms insert: %w", err)
		} else {
			defer vecStmt.Close()
		}
	}

	// Process in batches for embeddings
	for i := 0; i < total; i += batchSize {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		end := min(i+batchSize, total)
		batch := atoms[i:end]

		// Generate embeddings for batch (unless skipped)
		var embeddings [][]float32
		taskType := embedding.SelectTaskType(embedding.ContentTypePromptAtom, false)
		if !skipEmbeddings && engine != nil {
			texts := make([]string, len(batch))
			for j, atom := range batch {
				texts[j] = getTextForEmbedding(atom)
			}

			var embedErr error
			if batchAware, ok := engine.(embedding.TaskTypeBatchAwareEngine); ok && taskType != "" {
				embeddings, embedErr = batchAware.EmbedBatchWithTask(ctx, texts, taskType)
			} else if taskAware, ok := engine.(embedding.TaskTypeAwareEngine); ok && taskType != "" {
				embeddings = make([][]float32, len(texts))
				for j, text := range texts {
					vec, err := taskAware.EmbedWithTask(ctx, text, taskType)
					if err != nil {
						return fmt.Errorf("failed to embed atom %d: %w", i+j, err)
					}
					if len(vec) == 0 {
						return fmt.Errorf("empty embedding for atom %d", i+j)
					}
					embeddings[j] = vec
				}
			} else {
				embeddings, embedErr = engine.EmbedBatch(ctx, texts)
			}
			if embedErr != nil {
				return fmt.Errorf("failed to generate embeddings for batch %d: %w", i/batchSize, embedErr)
			}
			if len(embeddings) != len(batch) {
				return fmt.Errorf("embedding batch %d returned %d vectors for %d atoms", i/batchSize, len(embeddings), len(batch))
			}
		}

		var tagArgs []any
		var tagPlaceholders []string

		// Store each atom
		for j, atom := range batch {
			var embeddingBlob []byte
			var embeddingTask, embeddingModel any

			if !skipEmbeddings {
				if got := len(embeddings[j]); got != engine.Dimensions() || got == 0 {
					return fmt.Errorf("atom %s embedding dimensions: got %d, want %d", atom.ID, got, engine.Dimensions())
				}
				embeddingBlob = encodeFloat32Slice(embeddings[j])
				embeddingTask = taskType
				embeddingModel = engine.Name()
			}

			_, err := insertAtomStmt.Exec(
				atom.ID,
				atom.Version,
				atom.Content,
				atom.TokenCount,
				atom.ContentHash,
				nullableString(atom.Description),
				nullableString(atom.ContentConcise),
				nullableString(atom.ContentMin),
				atom.Category,
				nullableString(atom.Subcategory),
				importanceOf(ledger, atom),
				atom.IsMandatory,
				nullableString(atom.IsExclusive),
				embeddingBlob,
				embeddingTask,
				embeddingModel,
				atom.SourceFile,
			)
			if err != nil {
				return fmt.Errorf("failed to insert atom %s: %w", atom.ID, err)
			}

			for _, tag := range atom.ContextTags() {
				tagPlaceholders = append(tagPlaceholders, "(?, ?, ?)")
				tagArgs = append(tagArgs, atom.ID, tag.Dimension, tag.Tag)
			}

			// Also insert into vec_prompt_atoms if available
			if vecAvailable && vecStmt != nil && embeddingBlob != nil {
				if _, err := vecStmt.Exec(embeddingBlob, atom.ID, atom.Category, importanceOf(ledger, atom)); err != nil {
					return fmt.Errorf("failed to insert %s into vec_prompt_atoms: %w", atom.ID, err)
				}
			}
		}

		// Execute bulk tag inserts in chunks (SQLite limit is 32766 params, we use 3 per row)
		chunkSize := 500
		for k := 0; k < len(tagArgs); k += chunkSize * 3 {
			endK := min(k+chunkSize*3, len(tagArgs))

			chunkArgs := tagArgs[k:endK]
			chunkPlaceholders := tagPlaceholders[k/3 : endK/3]

			query := "INSERT OR IGNORE INTO atom_context_tags (atom_id, dimension, tag) VALUES " + strings.Join(chunkPlaceholders, ", ")
			if _, err := tx.Exec(query, chunkArgs...); err != nil {
				return fmt.Errorf("failed to bulk insert tags: %w", err)
			}
		}

		processed += len(batch)
		if skipEmbeddings {
			fmt.Printf("\r  Storing atoms... %d/%d", processed, total)
		} else {
			fmt.Printf("\r  Generating embeddings and storing... %d/%d", processed, total)
		}
	}
	fmt.Println() // New line after progress

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("failed to commit transaction: %w", err)
	}

	return nil
}

func getTextForEmbedding(atom *prompt.PromptAtom) string {
	if atom.Description != "" {
		return atom.Description
	}
	return atom.Content
}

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

// printSummary prints statistics about the generated database.
func printSummary(db *sql.DB) {
	fmt.Println()
	fmt.Println("--- Summary ---")

	// Total atoms
	var total int
	if err := db.QueryRow("SELECT COUNT(*) FROM prompt_atoms").Scan(&total); err == nil {
		fmt.Printf("  Total atoms: %d\n", total)
	}

	// Total tokens
	var totalTokens int
	if err := db.QueryRow("SELECT SUM(token_count) FROM prompt_atoms").Scan(&totalTokens); err == nil {
		fmt.Printf("  Total tokens: %d\n", totalTokens)
	}

	// Mandatory atoms
	var mandatory int
	if err := db.QueryRow("SELECT COUNT(*) FROM prompt_atoms WHERE is_mandatory = 1").Scan(&mandatory); err == nil {
		fmt.Printf("  Mandatory atoms: %d\n", mandatory)
	}

	// Atoms by category
	rows, err := db.Query(`
		SELECT category, COUNT(*) as cnt, SUM(token_count) as tokens
		FROM prompt_atoms
		GROUP BY category
		ORDER BY cnt DESC
	`)
	if err == nil {
		defer rows.Close()
		fmt.Println("  By category:")
		for rows.Next() {
			var cat string
			var cnt, tokens int
			if err := rows.Scan(&cat, &cnt, &tokens); err == nil {
				fmt.Printf("    %-20s %3d atoms (%5d tokens)\n", cat, cnt, tokens)
			}
		}
	}

	// Atoms by source file
	rows, err = db.Query(`
		SELECT source_file, COUNT(*) as cnt
		FROM prompt_atoms
		GROUP BY source_file
		ORDER BY cnt DESC
	`)
	if err == nil {
		defer rows.Close()
		fmt.Println("  By source file:")
		for rows.Next() {
			var file string
			var cnt int
			if err := rows.Scan(&file, &cnt); err == nil {
				fmt.Printf("    %-40s %d\n", file, cnt)
			}
		}
	}

	// Check vec_prompt_atoms
	var vecCount int
	if err := db.QueryRow("SELECT COUNT(*) FROM vec_prompt_atoms").Scan(&vecCount); err == nil {
		fmt.Printf("  vec_prompt_atoms entries: %d\n", vecCount)
	}

}
