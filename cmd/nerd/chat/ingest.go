package chat

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"codenerd/internal/embedding"
	"codenerd/internal/logging"
	"codenerd/internal/prompt"
	"codenerd/internal/sqlitepath"
	"codenerd/internal/sqlpragmas"
	"codenerd/internal/store"
	nerdsystem "codenerd/internal/system"
	"codenerd/internal/types"
	"codenerd/internal/workspace"

	tea "github.com/charmbracelet/bubbletea"
)

func (m Model) ingestAgentDocs(agentName, docPath string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := m.sessionOperationContext()
		defer cancel()

		registry := m.loadAgentRegistry()
		if registry == nil || len(registry.Agents) == 0 {
			return responseMsg("No agent registry found. Run `/init` or `/agents` first.")
		}

		var kbPath string
		for _, a := range registry.Agents {
			if strings.EqualFold(a.Name, agentName) {
				kbPath = a.KnowledgePath
				break
			}
		}
		if kbPath == "" {
			return responseMsg(fmt.Sprintf("Unknown agent %q. Run `/agents` to see available agents.", agentName))
		}

		root := strings.TrimSpace(docPath)
		if root == "" {
			return responseMsg("Usage: `/ingest <agent> <path>`")
		}
		if !filepath.IsAbs(root) {
			root = filepath.Join(m.workspace, root)
		}
		info, err := os.Stat(root)
		if err != nil {
			return responseMsg(fmt.Sprintf("Ingest failed: %v", err))
		}

		// Ensure KB directory exists (some agents may have missing DB directories).
		if err := os.MkdirAll(filepath.Dir(kbPath), 0755); err != nil {
			return responseMsg(fmt.Sprintf("Ingest failed: mkdir KB dir: %v", err))
		}

		// Create embedding engine (optional) so prompt_atoms get embeddings for vector search.
		var embeddingEngine embedding.EmbeddingEngine
		if m.Config != nil {
			embCfg := m.Config.GetEmbeddingConfig()
			if embCfg.Provider != "" {
				engine, err := embedding.NewEngine(embCfg.EngineConfig())
				if err != nil {
					logging.Boot("Warning: embedding engine init failed (ingest will proceed without embeddings): %v", err)
				} else {
					embeddingEngine = engine
				}
			}
		}

		// Ensure prompt_atoms schema and store ingested content as prompt atoms for JIT selection.
		dsn, err := sqlitepath.LiveURI(kbPath, "", true)
		if err != nil {
			return responseMsg(fmt.Sprintf("Ingest failed: invalid agent DB path: %v", err))
		}
		db, err := sql.Open("sqlite3", dsn)
		if err != nil {
			return responseMsg(fmt.Sprintf("Ingest failed: open agent DB: %v", err))
		}
		defer db.Close()
		sqlpragmas.ApplyDefaultPragmas(db, sqlpragmas.ProfileBulkBuild)

		atomLoader := prompt.NewAtomLoader(embeddingEngine)
		if err := atomLoader.EnsureSchema(ctx, db); err != nil {
			return responseMsg(fmt.Sprintf("Ingest failed: ensure prompt atom schema: %v", err))
		}

		// Also ingest into LocalStore tables (knowledge_atoms + vectors) when available.
		var localDB *store.LocalStore
		if ls, err := store.NewLocalStore(kbPath); err == nil {
			localDB = ls
			defer localDB.Close()
			if embeddingEngine != nil {
				localDB.SetEmbeddingEngine(embeddingEngine)
			}
		}

		files, err := collectIngestFiles(m.workspace, root, info.IsDir())
		if err != nil {
			return responseMsg(fmt.Sprintf("Ingest failed: %v", err))
		}
		if len(files) == 0 {
			return responseMsg("No ingestable files found (supported: .md, .txt, .yaml, .json, etc).")
		}

		var (
			promptAtomsStored int
			knowledgeChunks   int
			skippedFiles      []string
		)

		agentKey := strings.ToLower(agentName)
		for _, path := range files {
			data, err := os.ReadFile(path)
			if err != nil {
				skippedFiles = append(skippedFiles, path)
				continue
			}

			rel := types.CanonicalPath(m.workspace, path)

			chunks := chunkTextRunes(string(data), 2000)
			if len(chunks) == 0 {
				skippedFiles = append(skippedFiles, path)
				continue
			}

			sourceHash := prompt.HashContent(rel)[:8]
			if localDB != nil {
				// Both ends canonical: the root was stored absolute, so the
				// edge named a directory no other fact identified.
				_ = localDB.StoreLink(types.CanonicalPath(m.workspace, root), "/has_file", rel, 1.0, map[string]any{"path": rel})
			}

			// Collect batch data for vector storage
			var batchContents []string
			var batchMeta []map[string]any

			for idx, chunk := range chunks {
				chunkHash := prompt.HashContent(chunk)[:12]
				atomID := fmt.Sprintf("ingest/%s/%s/%03d/%s", agentKey, sourceHash, idx, chunkHash)

				content := fmt.Sprintf("SOURCE: %s (chunk %d/%d)\n\n%s", rel, idx+1, len(chunks), chunk)
				atom := prompt.NewPromptAtom(atomID, prompt.CategoryDomain, content)
				atom.IsMandatory = false
				atom.SourceFile = rel

				if err := atomLoader.StoreAtom(ctx, db, atom); err == nil {
					promptAtomsStored++
				}

				if localDB != nil {
					meta := map[string]any{
						"path":         rel,
						"chunk_index":  idx,
						"total":        len(chunks),
						"source":       "agent_ingest",
						"agent":        agentName,
						"content_type": contentTypeForIngestPath(rel),
					}
					batchContents = append(batchContents, chunk)
					batchMeta = append(batchMeta, meta)
					_ = localDB.StoreKnowledgeAtom(rel, chunk, 0.9, "chat/ingest")
					_ = localDB.StoreLink(rel, "/has_chunk", fmt.Sprintf("%s#%d", rel, idx), 0.5, meta)
				}
			}

			// Batch-store vectors per file to reduce fsync overhead
			if localDB != nil && len(batchContents) > 0 {
				stored, err := localDB.StoreVectorBatchWithEmbedding(ctx, batchContents, batchMeta)
				if err != nil {
					logging.Get(logging.CategoryStore).Warn("Batch vector store for %s: stored %d/%d: %v", rel, stored, len(batchContents), err)
				}
				knowledgeChunks += stored
			}
		}

		// Update .nerd/agents.json KB size/status for UI immediately.
		if err := nerdsystem.SyncAgentRegistryFromDisk(m.workspace); err != nil {
			logging.Get(logging.CategoryContext).Warn("Failed to sync agent registry after ingest: %v", err)
		}

		var sb strings.Builder
		sb.WriteString("## Ingest Complete\n\n")
		sb.WriteString(fmt.Sprintf("- Agent: %s\n", agentName))
		sb.WriteString(fmt.Sprintf("- KB: %s\n", kbPath))
		sb.WriteString(fmt.Sprintf("- Source: %s\n", root))
		sb.WriteString(fmt.Sprintf("- Files: %d\n", len(files)))
		sb.WriteString(fmt.Sprintf("- Prompt atoms stored: %d\n", promptAtomsStored))
		if localDB != nil {
			sb.WriteString(fmt.Sprintf("- Knowledge chunks stored: %d\n", knowledgeChunks))
		} else {
			sb.WriteString("- Knowledge chunks stored: 0 (LocalStore unavailable)\n")
		}
		if len(skippedFiles) > 0 {
			sb.WriteString(fmt.Sprintf("\nSkipped %d file(s) due to read/parse errors.\n", len(skippedFiles)))
		}
		sb.WriteString("\nNext: `/spawn " + agentName + " <task>` (the agent can now retrieve this content via JIT vector search if embeddings are enabled).")
		return responseMsg(sb.String())
	}
}

func collectIngestFiles(workspaceRoot, root string, isDir bool) ([]string, error) {
	memRoot := workspaceRoot
	if strings.TrimSpace(memRoot) == "" {
		memRoot = root
		if !isDir {
			memRoot = filepath.Dir(root)
		}
	}
	mem, err := workspace.For(memRoot)
	if err != nil {
		return nil, err
	}
	if err := mem.Refresh(); err != nil {
		return nil, err
	}
	if !isDir {
		if !isSupportedIngestExt(root) {
			return nil, nil
		}
		ok, admErr := mem.Admit(root, false)
		if admErr != nil || !ok {
			return nil, nil
		}
		return []string{root}, nil
	}

	var files []string
	if err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		member, admErr := mem.Admit(path, d.IsDir())
		if admErr != nil {
			return admErr
		}
		if !member || d.IsDir() {
			return nil
		}
		if !isSupportedIngestExt(path) {
			return nil
		}
		files = append(files, path)
		return nil
	}); err != nil {
		return nil, err
	}
	return files, nil
}

// chunkTextRunes splits text into chunks of approximately maxLen runes,
// preferring to break on paragraph (\n\n), line (\n), or word (' ') boundaries
// to preserve semantic integrity for RAG embeddings.
func chunkTextRunes(text string, maxLen int) []string {
	if maxLen <= 0 {
		maxLen = 2000
	}
	if len(text) == 0 {
		return nil
	}

	var chunks []string
	remaining := text
	for len(remaining) > 0 {
		if len([]rune(remaining)) <= maxLen {
			chunks = append(chunks, remaining)
			break
		}

		// Work in rune-space for the boundary search
		rs := []rune(remaining)
		limit := min(maxLen, len(rs))
		candidate := string(rs[:limit])

		// Try paragraph break first, then line break, then space
		splitIdx := -1
		if idx := strings.LastIndex(candidate, "\n\n"); idx > 0 {
			splitIdx = idx + 2 // include the double-newline in current chunk
		} else if idx := strings.LastIndex(candidate, "\n"); idx > 0 {
			splitIdx = idx + 1
		} else if idx := strings.LastIndex(candidate, " "); idx > 0 {
			splitIdx = idx + 1
		}

		if splitIdx <= 0 {
			// No boundary found — hard split as fallback (e.g., very long URL)
			splitIdx = len(candidate)
		}

		chunks = append(chunks, strings.TrimRight(remaining[:splitIdx], " "))
		remaining = remaining[splitIdx:]
		// Trim leading whitespace from next chunk to avoid blank-prefix embeddings
		remaining = strings.TrimLeft(remaining, " ")
	}
	return chunks
}

func isSupportedIngestExt(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".md", ".mdx", ".txt", ".rst", ".adoc", ".asciidoc",
		".yaml", ".yml", ".json", ".toml", ".ini", ".cfg",
		".go", ".ts", ".tsx", ".js", ".jsx", ".cs", ".java", ".py", ".mg", ".gl":
		return true
	default:
		return false
	}
}

func contentTypeForIngestPath(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".go", ".ts", ".tsx", ".js", ".jsx", ".cs", ".java", ".py", ".mg", ".gl":
		return "code"
	case ".md", ".mdx", ".txt", ".rst", ".adoc", ".asciidoc",
		".yaml", ".yml", ".json", ".toml", ".ini", ".cfg":
		return "documentation"
	default:
		return "documentation"
	}
}
