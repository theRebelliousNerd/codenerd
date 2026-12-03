package store

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

const migrationVersionFixture = `
	CREATE TABLE schema_versions (
		id INTEGER PRIMARY KEY,
		version INTEGER NOT NULL,
		applied_at DATETIME DEFAULT '2025-01-02 03:04:05',
		description TEXT
	);
`

func openMigrationFixture(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", path)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	return db
}

func execMigrationFixture(t *testing.T, db *sql.DB, query string) {
	t.Helper()
	_, err := db.Exec(query)
	require.NoError(t, err)
}

func TestRunAllMigrations_FailedVersionStampRestoresPriorDatabase(t *testing.T) {
	cases := []struct {
		name           string
		knowledge      bool
		seedVersion    bool
		fault          string
		wantStampError string
	}{
		{"non_knowledge", false, false, "RAISE(ABORT, 'stamp refused by fixture')", "stamp refused by fixture"},
		{"knowledge", true, true, "RAISE(ABORT, 'stamp refused by fixture')", "stamp refused by fixture"},
		{"ignored_knowledge_stamp", true, false, "RAISE(IGNORE)", "verify schema version"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "agent.db")
			db := openMigrationFixture(t, path)
			execMigrationFixture(t, db, migrationVersionFixture)
			execMigrationFixture(t, db, "CREATE TABLE retained (id INTEGER PRIMARY KEY, content TEXT); INSERT INTO retained VALUES (1, 'original')")
			inputVersion := 0
			if tc.knowledge {
				inputVersion = 1
				execMigrationFixture(t, db, "CREATE TABLE knowledge_atoms (id INTEGER PRIMARY KEY, concept TEXT, content TEXT); INSERT INTO knowledge_atoms VALUES (1, 'guide', 'preserved')")
			}
			if tc.seedVersion {
				execMigrationFixture(t, db, "INSERT INTO schema_versions (version) VALUES (1)")
			}
			execMigrationFixture(t, db, "CREATE TRIGGER prevent_stamp BEFORE INSERT ON schema_versions BEGIN SELECT "+tc.fault+"; END;")
			require.Equal(t, inputVersion, GetSchemaVersion(db))
			require.NoError(t, db.Close())

			report, migrationErr := MigrateKnowledgeDB(path)
			after := openMigrationFixture(t, path)
			version, err := getSchemaVersion(after)
			require.NoError(t, err)
			var stamps int
			require.NoError(t, after.QueryRow("SELECT COUNT(*) FROM schema_versions WHERE version = ?", CurrentSchemaVersion).Scan(&stamps))
			if migrationErr == nil {
				t.Fatalf("stamp fault reported success: report=%+v, readback=v%d, target stamp rows=%d, embedding column present=%v",
					report, version, stamps, columnExists(after, "knowledge_atoms", "embedding"))
			}
			require.ErrorContains(t, migrationErr, tc.wantStampError)
			require.Nil(t, report)
			require.Equal(t, inputVersion, version)
			require.Zero(t, stamps)
			var content string
			require.NoError(t, after.QueryRow("SELECT content FROM retained WHERE id = 1").Scan(&content))
			require.Equal(t, "original", content)
			if tc.knowledge {
				require.False(t, columnExists(after, "knowledge_atoms", "embedding"))
				require.False(t, columnExists(after, "knowledge_atoms", "content_hash"))
				require.NoError(t, after.QueryRow("SELECT content FROM knowledge_atoms WHERE id = 1").Scan(&content))
				require.Equal(t, "preserved", content)
			}

			execMigrationFixture(t, after, "DROP TRIGGER prevent_stamp")
			require.NoError(t, after.Close())
			retry, err := MigrateKnowledgeDB(path)
			require.NoError(t, err)
			require.Equal(t, inputVersion, retry.FromVersion)
			require.Equal(t, CurrentSchemaVersion, retry.ToVersion)
			require.Empty(t, retry.Warnings)
			if tc.knowledge {
				require.Equal(t, 3, retry.MigrationsRun)
				require.Equal(t, 1, retry.HashesComputed)
			} else {
				require.Zero(t, retry.MigrationsRun)
			}

			reopened := openMigrationFixture(t, path)
			require.Equal(t, CurrentSchemaVersion, GetSchemaVersion(reopened))
			require.NoError(t, reopened.QueryRow("SELECT COUNT(*) FROM schema_versions WHERE version = ?", CurrentSchemaVersion).Scan(&stamps))
			require.Equal(t, 1, stamps)
			require.NoError(t, reopened.QueryRow("SELECT content FROM retained WHERE id = 1").Scan(&content))
			require.Equal(t, "original", content)
		})
	}
}

func TestRunAllMigrations_AheadOfTargetReportsPersistedVersion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "newer.db")
	db := openMigrationFixture(t, path)
	execMigrationFixture(t, db, migrationVersionFixture+"INSERT INTO schema_versions (version) VALUES (7)")
	require.NoError(t, db.Close())

	report, err := RunAllMigrations(path, CurrentSchemaVersion)
	require.NoError(t, err)
	require.Equal(t, 7, report.FromVersion)
	require.Equal(t, 7, report.ToVersion)
	require.Zero(t, report.MigrationsRun)
	require.Empty(t, report.BackupPath)
}

func TestRunAllMigrations_OptionalHashBackfillErrorDoesNotUndoVerifiedStamp(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	db := openMigrationFixture(t, path)
	// Missing legacy concept data makes the hash query fail, while the
	// mandatory migration and schema stamp can still complete.
	execMigrationFixture(t, db, migrationVersionFixture+"INSERT INTO schema_versions (version) VALUES (3)")
	execMigrationFixture(t, db, "CREATE TABLE knowledge_atoms (id INTEGER PRIMARY KEY, content TEXT); INSERT INTO knowledge_atoms VALUES (1, 'preserved')")
	require.NoError(t, db.Close())

	report, err := MigrateKnowledgeDB(path)
	require.NoError(t, err)
	require.Equal(t, CurrentSchemaVersion, report.ToVersion)
	require.Zero(t, report.HashesComputed)
	require.Len(t, report.Warnings, 1)
	require.Contains(t, report.Warnings[0], "Hash backfill had issues")
	require.Contains(t, report.Warnings[0], "no such column: concept")
	reopened := openMigrationFixture(t, path)
	require.Equal(t, CurrentSchemaVersion, GetSchemaVersion(reopened))
	require.True(t, columnExists(reopened, "knowledge_atoms", "content_hash"))
	var content string
	require.NoError(t, reopened.QueryRow("SELECT content FROM knowledge_atoms WHERE id = 1").Scan(&content))
	require.Equal(t, "preserved", content)
}
