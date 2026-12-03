package system

import (
	"database/sql"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	evolution "codenerd/internal/autopoiesis/prompt_evolution"
	ctxlearn "codenerd/internal/context"
	"codenerd/internal/core"
	"codenerd/internal/mcp"
	"codenerd/internal/northstar"
	"codenerd/internal/perception"
	"codenerd/internal/prompt"

	"github.com/stretchr/testify/require"
)

func exactConsumerTestDB(t *testing.T, path, query string) *sql.DB {
	t.Helper()
	uri := url.URL{Scheme: "file", Path: path, RawQuery: query}
	db, err := sql.Open("sqlite3", uri.String())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	return db
}

func TestWorkspaceSQLiteConsumersKeepFileIdentity(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("question marks are legal filename characters on Unix")
	}

	base := t.TempDir()
	workspace := filepath.Join(base, "work?trees#100%.local")
	nerdDir := filepath.Join(workspace, ".nerd")
	require.NoError(t, os.MkdirAll(nerdDir, 0o700))
	neighbor := filepath.Join(base, "work")
	neighborBytes := []byte("a file adjacent to the exact path")
	require.NoError(t, os.WriteFile(neighbor, neighborBytes, 0o600))

	ctx := t.Context()
	stores := []struct {
		file, table string
		open        func(string) (io.Closer, error)
	}{
		{"mcp_tools.db", "mcp_servers", func(path string) (io.Closer, error) {
			return mcp.NewMCPToolStore(path, nil)
		}},
		{"northstar_knowledge.db", "vision", func(string) (io.Closer, error) {
			return northstar.NewStore(nerdDir)
		}},
		{"context_feedback.db", "context_feedback", func(path string) (io.Closer, error) {
			return ctxlearn.NewContextFeedbackStore(path)
		}},
		{"intent_embeddings.db", "embedding_cache", func(path string) (io.Closer, error) {
			return perception.NewEmbeddedCorpusStoreWithCacheWithContext(ctx, 3, path)
		}},
		{"prompts/evolution.db", "execution_records", func(string) (io.Closer, error) {
			return evolution.NewFeedbackCollector(nerdDir)
		}},
		{"prompts/strategies.db", "strategies", func(string) (io.Closer, error) {
			return evolution.NewStrategyStore(nerdDir)
		}},
	}
	for _, site := range stores {
		t.Run(site.table, func(t *testing.T) {
			path := filepath.Join(nerdDir, filepath.FromSlash(site.file))
			opened, err := site.open(path)
			require.NoError(t, err)
			require.NoError(t, opened.Close())
			require.FileExists(t, path)
			db := exactConsumerTestDB(t, path, "mode=ro")
			var table string
			require.NoError(t, db.QueryRow("SELECT name FROM sqlite_schema WHERE name = ? AND type = 'table'", site.table).Scan(&table))
			require.Equal(t, site.table, table)
			got, err := os.ReadFile(neighbor)
			require.NoError(t, err)
			require.Equal(t, neighborBytes, got)
		})
	}
}

func TestProjectPromptCorpusAndAgentCountUseExactSQLiteFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("question marks are legal filename characters on Unix")
	}

	dir := t.TempDir()
	workspace := filepath.Join(dir, "project?branch")
	factsDir := filepath.Join(workspace, ".nerd", "mangle")
	require.NoError(t, os.MkdirAll(factsDir, 0o700))
	hybrid := []byte("PROMPT: /prefix_identity [domain] -> \"project corpus identity\"\n")
	require.NoError(t, os.WriteFile(filepath.Join(factsDir, "extensions.mg"), hybrid, 0o600))
	neighbor := filepath.Join(dir, "project")
	require.NoError(t, os.WriteFile(neighbor, []byte("adjacent corpus"), 0o600))
	kernel, err := core.NewRealKernelWithWorkspace(workspace)
	require.NoError(t, err)
	inserted, err := IngestHybridPrompts(t.Context(), workspace, kernel, prompt.NewAtomLoader(nil))
	require.NoError(t, err)
	require.Positive(t, inserted)

	corpus := filepath.Join(workspace, ".nerd", "prompts", "corpus.db")
	db := exactConsumerTestDB(t, corpus, "mode=ro")
	var content string
	require.NoError(t, db.QueryRow("SELECT content FROM prompt_atoms WHERE content = 'project corpus identity'").Scan(&content))
	require.Equal(t, "project corpus identity", content)
	contents, err := os.ReadFile(neighbor)
	require.NoError(t, err)
	require.Equal(t, "adjacent corpus", string(contents))

	kb := filepath.Join(dir, "knowledge?branch.db")
	seed := exactConsumerTestDB(t, kb, "")
	_, err = seed.Exec("CREATE TABLE knowledge_atoms (value TEXT); INSERT INTO knowledge_atoms VALUES ('only here')")
	require.NoError(t, err)
	require.NoError(t, seed.Close())

	count, err := countAgentAtoms(kb)
	require.NoError(t, err)
	require.Equal(t, 1, count)
	check := exactConsumerTestDB(t, kb, "mode=ro")
	var journal string
	require.NoError(t, check.QueryRow("PRAGMA journal_mode").Scan(&journal))
	require.Equal(t, "delete", journal, "the reader must not change the database journal mode")
	_, _ = countAgentAtoms(filepath.Join(dir, "missing?agent.db"))
	require.NoFileExists(t, filepath.Join(dir, "missing?agent.db"))
	require.NoFileExists(t, filepath.Join(dir, "missing"))
	require.NoFileExists(t, filepath.Join(dir, "knowledge"))
}
