package store

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestMigrateAllAgentDBs_ReportsPartialResultsAndVerifiedVersions(t *testing.T) {
	nerdDir := t.TempDir()
	shardsDir := filepath.Join(nerdDir, "shards")
	require.NoError(t, os.Mkdir(shardsDir, 0755))
	for _, name := range []string{"b_failed", "c_success", "d_current"} {
		db := openMigrationFixture(t, filepath.Join(shardsDir, name+".db"))
		execMigrationFixture(t, db, migrationVersionFixture)
		if name == "d_current" {
			execMigrationFixture(t, db, "INSERT INTO schema_versions (version) VALUES (7)")
		} else {
			execMigrationFixture(t, db, "INSERT INTO schema_versions (version) VALUES (3)")
			execMigrationFixture(t, db, "CREATE TABLE knowledge_atoms (id INTEGER PRIMARY KEY, concept TEXT, content TEXT); INSERT INTO knowledge_atoms VALUES (1, 'guide', 'preserved')")
		}
		if name == "b_failed" {
			execMigrationFixture(t, db, "CREATE TRIGGER prevent_stamp BEFORE INSERT ON schema_versions BEGIN SELECT RAISE(ABORT, 'fixture rejects stamp'); END")
		}
		require.NoError(t, db.Close())
	}
	require.NoError(t, os.WriteFile(filepath.Join(shardsDir, "a_unreadable.db"), []byte("not a SQLite database"), 0600))
	require.NoError(t, os.WriteFile(filepath.Join(shardsDir, "excluded_learnings.db"), []byte("should be skipped"), 0600))

	results, err := MigrateAllAgentDBs(nerdDir)
	require.ErrorContains(t, err, "inspect shard a_unreadable")
	require.ErrorContains(t, err, "migrate shard b_failed")
	require.ErrorContains(t, err, "fixture rejects stamp")
	require.Len(t, results, 2)
	failed := results["b_failed"]
	require.NotNil(t, failed)
	require.Equal(t, 3, failed.FromVersion)
	require.Equal(t, 3, failed.ToVersion)
	require.Zero(t, failed.MigrationsRun)
	require.Zero(t, failed.HashesComputed)
	require.Len(t, failed.Warnings, 1)
	require.Contains(t, failed.Warnings[0], "fixture rejects stamp")
	succeeded := results["c_success"]
	require.NotNil(t, succeeded)
	require.Equal(t, 3, succeeded.FromVersion)
	require.Equal(t, CurrentSchemaVersion, succeeded.ToVersion)
	require.Equal(t, 1, succeeded.MigrationsRun)
	require.Equal(t, 1, succeeded.HashesComputed)
	require.Empty(t, succeeded.Warnings)
}
