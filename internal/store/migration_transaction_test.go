package store

import (
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func waitForMigrationBackups(t *testing.T, dbPath string, count int) []string {
	t.Helper()
	var backups []string
	require.Eventually(t, func() bool {
		matches, err := filepath.Glob(dbPath + ".backup_*")
		if err == nil && len(matches) == count {
			backups = matches
			return true
		}
		return false
	}, 5*time.Second, 5*time.Millisecond)
	return backups
}

func TestRunAllMigrations_RejectedStampKeepsAnIndependentCommit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "knowledge.db")
	writer := openMigrationFixture(t, path)
	execMigrationFixture(t, writer, "PRAGMA journal_mode = WAL")
	execMigrationFixture(t, writer, migrationVersionFixture+`
		INSERT INTO schema_versions (version) VALUES (1);
		CREATE TABLE knowledge_atoms (id INTEGER PRIMARY KEY, concept TEXT, content TEXT);
		INSERT INTO knowledge_atoms VALUES (1, 'guide', 'retained');
		CREATE TABLE unrelated (content TEXT);
		CREATE TRIGGER prevent_stamp BEFORE INSERT ON schema_versions
		BEGIN SELECT RAISE(ABORT, 'fixture rejects stamp'); END;
	`)
	tx, err := writer.Begin()
	require.NoError(t, err)
	_, err = tx.Exec("INSERT INTO unrelated VALUES ('independent commit')")
	require.NoError(t, err)

	var report *MigrationResult
	var migrationErr error
	done := make(chan struct{})
	go func() {
		defer close(done)
		report, migrationErr = MigrateKnowledgeDB(path)
	}()
	defer func() {
		_ = tx.Rollback()
		<-done
	}()

	// This transaction owns the writer slot. The published, validated
	// recovery backup takes its snapshot while the unrelated row is invisible.
	backups := waitForMigrationBackups(t, path, 1)
	require.NoError(t, tx.Commit())
	<-done
	require.ErrorContains(t, migrationErr, "fixture rejects stamp")
	require.Nil(t, report)

	backup := openMigrationFixture(t, backups[0])
	require.Zero(t, countRows(t, backup, "unrelated"))
	require.Equal(t, 1, GetSchemaVersion(backup))
	require.Equal(t, 1, GetSchemaVersion(writer))
	require.False(t, columnExists(writer, "knowledge_atoms", "embedding"))
	require.False(t, columnExists(writer, "knowledge_atoms", "content_hash"))
	var content string
	require.NoError(t, writer.QueryRow("SELECT content FROM unrelated").Scan(&content))
	require.Equal(t, "independent commit", content)
}

func TestRunAllMigrations_ConcurrentRunsRecheckVersionAfterWriterAdmission(t *testing.T) {
	path := filepath.Join(t.TempDir(), "knowledge.db")
	writer := openMigrationFixture(t, path)
	execMigrationFixture(t, writer, "PRAGMA journal_mode = WAL")
	execMigrationFixture(t, writer, migrationVersionFixture+`
		INSERT INTO schema_versions (version) VALUES (1);
		CREATE TABLE knowledge_atoms (id INTEGER PRIMARY KEY, concept TEXT, content TEXT);
		INSERT INTO knowledge_atoms VALUES (1, 'guide', 'retained');
		CREATE TABLE unrelated (content TEXT);
	`)
	tx, err := writer.Begin()
	require.NoError(t, err)
	_, err = tx.Exec("INSERT INTO unrelated VALUES ('release both migrations together')")
	require.NoError(t, err)

	var results [2]struct {
		report *MigrationResult
		err    error
	}
	var migrations sync.WaitGroup
	for i := range results {
		migrations.Go(func() { results[i].report, results[i].err = MigrateKnowledgeDB(path) })
	}
	defer func() {
		_ = tx.Rollback()
		migrations.Wait()
	}()
	// Both runs inspected v1 and created a backup before either can write.
	backups := waitForMigrationBackups(t, path, len(results))
	require.NoError(t, tx.Commit())
	migrations.Wait()

	upgraded := 0
	var reportedBackups []string
	for _, result := range results {
		require.NoError(t, result.err)
		require.Equal(t, CurrentSchemaVersion, result.report.ToVersion)
		require.FileExists(t, result.report.BackupPath)
		reportedBackups = append(reportedBackups, result.report.BackupPath)
		if result.report.MigrationsRun == 0 {
			require.Equal(t, CurrentSchemaVersion, result.report.FromVersion)
			continue
		}
		upgraded++
		require.Equal(t, 1, result.report.FromVersion)
		require.Equal(t, 3, result.report.MigrationsRun)
	}
	require.Equal(t, 1, upgraded)
	require.ElementsMatch(t, backups, reportedBackups)
	var stamps int
	require.NoError(t, writer.QueryRow("SELECT COUNT(*) FROM schema_versions WHERE version = ?", CurrentSchemaVersion).Scan(&stamps))
	require.Equal(t, 1, stamps)
	require.Equal(t, 1, countRows(t, writer, "unrelated"))
}
