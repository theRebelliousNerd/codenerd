package chat

import (
	"database/sql"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestIngestAgentDocsUsesOneExactDatabase(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("question marks are legal filename characters on Unix")
	}

	root := t.TempDir()
	nerdDir := filepath.Join(root, ".nerd")
	require.NoError(t, os.MkdirAll(nerdDir, 0o700))
	kbPath := filepath.Join(nerdDir, "specialist?branch#100%.db")
	neighbor := filepath.Join(nerdDir, "specialist")
	neighborContents := []byte("existing file beside this knowledge database")
	require.NoError(t, os.WriteFile(neighbor, neighborContents, 0o600))
	registry, err := json.Marshal(AgentRegistry{
		Agents: []RegisteredAgent{{Name: "specialist", KnowledgePath: kbPath}},
	})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(nerdDir, "agents.json"), registry, 0o600))
	const source = "docs.txt"
	require.NoError(t, os.WriteFile(filepath.Join(root, source), []byte("This is the exact KB content.\n"), 0o600))

	msg := (Model{workspace: root}).ingestAgentDocs("specialist", source)()
	require.IsType(t, responseMsg(""), msg)
	require.Contains(t, string(msg.(responseMsg)), "Prompt atoms stored: 1")
	require.FileExists(t, kbPath)

	uri := url.URL{Scheme: "file", Path: kbPath, RawQuery: "mode=ro"}
	db, err := sql.Open("sqlite3", uri.String())
	require.NoError(t, err)
	defer db.Close()
	var atoms int
	require.NoError(t, db.QueryRow("SELECT COUNT(*) FROM prompt_atoms WHERE source_file = ?", source).Scan(&atoms))
	require.Equal(t, 1, atoms)
	require.NoError(t, db.QueryRow("SELECT COUNT(*) FROM knowledge_atoms").Scan(&atoms))
	require.Equal(t, 1, atoms)

	contents, err := os.ReadFile(neighbor)
	require.NoError(t, err)
	require.Equal(t, neighborContents, contents)
}
