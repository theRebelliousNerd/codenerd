package init

import (
	"database/sql"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"codenerd/internal/store"

	"github.com/stretchr/testify/require"
)

func TestInitCorpusAndValidationUseExactSQLiteFiles(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("question marks are legal filename characters on Unix")
	}

	parent := t.TempDir()
	workspace := filepath.Join(parent, "proj?feature#100%")
	nerdDir := filepath.Join(workspace, ".nerd")
	neighbor := filepath.Join(parent, "proj")
	neighborContents := []byte("do not open this neighboring file")
	require.NoError(t, os.WriteFile(neighbor, neighborContents, 0o600))
	ini := &Initializer{config: InitConfig{Workspace: workspace}}
	ini.projectAtoms = ini.buildProjectAtoms(ProjectProfile{Language: "go", BuildSystem: "go"})
	ctx := t.Context()
	require.NoError(t, ini.initializePromptDatabase(ctx, nerdDir))
	const ecosystemID = "project/sqlite/exact-path"
	result := &InitResult{}
	ini.persistEcosystemAtoms(ctx, []*store.PromptAtom{{
		AtomID: ecosystemID, Content: "ecosystem atom at the exact path", Category: "domain",
	}}, result)
	require.Empty(t, result.Warnings)
	corpus := filepath.Join(nerdDir, "prompts", "corpus.db")
	require.FileExists(t, corpus)
	corpusURI := url.URL{Scheme: "file", Path: corpus, RawQuery: "mode=ro"}
	read, err := sql.Open("sqlite3", corpusURI.String())
	require.NoError(t, err)
	defer read.Close()
	require.Equal(t, 1, countCorpusAtom(t, read, "project/go/conventions"))
	require.Equal(t, 1, countCorpusAtom(t, read, ecosystemID))

	kb := filepath.Join(workspace, "seed_knowledge.db")
	kbURI := url.URL{Scheme: "file", Path: kb}
	seed, err := sql.Open("sqlite3", kbURI.String())
	require.NoError(t, err)
	_, err = seed.Exec(`
		CREATE TABLE knowledge_atoms (content_hash TEXT);
		INSERT INTO knowledge_atoms VALUES ('present');
		CREATE TABLE cold_storage (value TEXT);
		CREATE TABLE vectors (value TEXT);
		CREATE TABLE knowledge_graph (value TEXT);
	`)
	require.NoError(t, err)
	require.NoError(t, seed.Close())

	validation, err := ValidateAgentDB(kb)
	require.NoError(t, err)
	require.Equal(t, kb, validation.DBPath)
	require.True(t, validation.TablesOK)
	require.Equal(t, 1, validation.TotalAtoms)
	kbURI.RawQuery = "mode=ro"
	validated, err := sql.Open("sqlite3", kbURI.String())
	require.NoError(t, err)
	defer validated.Close()
	var journal string
	require.NoError(t, validated.QueryRow("PRAGMA journal_mode").Scan(&journal))
	require.Equal(t, "delete", journal)
	contents, err := os.ReadFile(neighbor)
	require.NoError(t, err)
	require.Equal(t, neighborContents, contents)
}
