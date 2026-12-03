package init

import (
	"bytes"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"codenerd/internal/store"

	"github.com/stretchr/testify/require"
)

func TestPhase0MigrationReportsSuccessfulAndFailedShards(t *testing.T) {
	workspace := t.TempDir()
	shardsDir := filepath.Join(workspace, ".nerd", "shards")
	require.NoError(t, os.MkdirAll(shardsDir, 0755))
	createShard := func(name string, statements ...string) string {
		t.Helper()
		path := filepath.Join(shardsDir, name+".db")
		db, err := sql.Open("sqlite3", path)
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, db.Close()) })
		_, err = db.Exec(`
			CREATE TABLE schema_versions (
				version INTEGER NOT NULL,
				applied_at DATETIME DEFAULT '2025-01-02 03:04:05',
				description TEXT
			);
		`)
		require.NoError(t, err)
		for _, statement := range statements {
			_, err = db.Exec(statement)
			require.NoError(t, err)
		}
		require.NoError(t, db.Close())
		return path
	}
	const version3 = "INSERT INTO schema_versions (version) VALUES (3)"
	good := createShard("c_good", version3,
		"CREATE TABLE knowledge_atoms (id INTEGER PRIMARY KEY, content TEXT); INSERT INTO knowledge_atoms VALUES (1, 'retained')")
	failed := createShard("a_failed", version3,
		"CREATE TABLE knowledge_atoms (id INTEGER PRIMARY KEY, concept TEXT, content TEXT)",
		"CREATE TRIGGER prevent_stamp BEFORE INSERT ON schema_versions BEGIN SELECT RAISE(ABORT, 'fixture rejects stamp'); END")
	stamped := createShard("b_stamped_only")

	var out bytes.Buffer
	i := &Initializer{config: InitConfig{Workspace: workspace}, out: &out}
	result := &InitResult{}
	i.runPhase0Migrations(newPhaseRunner(i), result)
	result.Success = initializationSucceeded(result)
	i.printSummary(result, ProjectProfile{})

	require.False(t, result.Success)
	require.Len(t, result.Failures, 1)
	require.Contains(t, result.Failures[0], "migrate shard a_failed")
	require.Contains(t, result.Failures[0], "fixture rejects stamp")
	require.Len(t, result.Warnings, 1)
	require.Contains(t, result.Warnings[0], "c_good")
	require.Contains(t, result.Warnings[0], "Hash backfill had issues")
	require.Contains(t, out.String(), "Migrated b_stamped_only database schema (v0 → v4)")
	require.Contains(t, out.String(), "Migrated c_good database schema (v3 → v4)")
	require.NotContains(t, out.String(), "Migrated a_failed database schema")
	require.Contains(t, out.String(), "INITIALIZATION INCOMPLETE")
	require.Contains(t, out.String(), "fixture rejects stamp")
	validation, err := ValidateAgentDB(good)
	require.NoError(t, err)
	require.Equal(t, store.CurrentSchemaVersion, validation.SchemaVersion)
	for path, want := range map[string]int{failed: 3, stamped: store.CurrentSchemaVersion} {
		_, got, err := store.CheckMigrationNeeded(path)
		require.NoError(t, err)
		require.Equal(t, want, got)
	}
}
