package store

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"codenerd/internal/sqlitepath"
)

func TestBackupIncludesCommitsWhileEarlierReaderIsActive(t *testing.T) {
	path := filepath.Join(t.TempDir(), "live.db")
	writer := openWALTestDB(t, path)
	_, err := writer.Exec("INSERT INTO t (v) VALUES ('before')")
	require.NoError(t, err)

	reader, err := writer.BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true})
	require.NoError(t, err)
	t.Cleanup(func() { _ = reader.Rollback() })
	var count int
	require.NoError(t, reader.QueryRow("SELECT COUNT(*) FROM t").Scan(&count))
	require.Equal(t, 1, count)

	// The pinned reader cannot advance, but the later WAL commit must still
	// be visible from the newly opened backup source connection.
	_, err = writer.Exec("INSERT INTO t (v) VALUES ('after')")
	require.NoError(t, err)
	require.NoError(t, reader.QueryRow("SELECT COUNT(*) FROM t").Scan(&count))
	require.Equal(t, 1, count)
	backup, err := CreateBackup(path)
	require.NoError(t, err)

	copy := openBackupSnapshotFixture(t, backup)
	var integrity string
	require.NoError(t, copy.QueryRow("PRAGMA integrity_check").Scan(&integrity))
	require.Equal(t, "ok", integrity)
	require.Equal(t, 2, countRows(t, copy, "t"))
}

func TestBackupKeepsEarlierSnapshotOnRepeatedCalls(t *testing.T) {
	path := filepath.Join(t.TempDir(), "live.db")
	writer := openWALTestDB(t, path)
	_, err := writer.Exec("INSERT INTO t (v) VALUES ('before')")
	require.NoError(t, err)
	first, err := CreateBackup(path)
	require.NoError(t, err)
	_, err = writer.Exec("INSERT INTO t (v) VALUES ('after')")
	require.NoError(t, err)
	second, err := CreateBackup(path)
	require.NoError(t, err)
	require.NotEqual(t, first, second)
	require.Equal(t, 1, countRows(t, openBackupSnapshotFixture(t, first), "t"))
	require.Equal(t, 2, countRows(t, openBackupSnapshotFixture(t, second), "t"))
}

func TestRestoreRejectsInvalidCopyAndKeepsLiveDatabase(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "live.db")
	writer := openWALTestDB(t, path)
	_, err := writer.Exec("INSERT INTO t (v) VALUES ('keep')")
	require.NoError(t, err)
	require.NoError(t, writer.Close())
	before, err := os.ReadFile(path)
	require.NoError(t, err)

	corrupt := filepath.Join(root, "invalid.db")
	require.NoError(t, os.WriteFile(corrupt, []byte("not SQLite"), 0o600))
	empty := filepath.Join(root, "empty.db")
	require.NoError(t, os.WriteFile(empty, nil, 0o600))
	for _, input := range []string{corrupt, empty, root, filepath.Join(root, "missing.db"), path} {
		require.Error(t, RestoreBackup(path, input))
		after, err := os.ReadFile(path)
		require.NoError(t, err)
		require.Equal(t, before, after)
	}
}

func openBackupSnapshotFixture(t *testing.T, path string) *sql.DB {
	t.Helper()
	dsn, err := sqlitepath.URI(path, "mode=ro")
	require.NoError(t, err)
	db, err := sql.Open("sqlite3", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	return db
}

func TestRestoreUpdatesLiveWALDatabaseWithEarlierReader(t *testing.T) {
	path := filepath.Join(t.TempDir(), "live.db")
	writer := openWALTestDB(t, path)
	_, err := writer.Exec("INSERT INTO t (v) VALUES ('before')")
	require.NoError(t, err)
	backup, err := CreateBackup(path)
	require.NoError(t, err)
	_, err = writer.Exec("INSERT INTO t (v) VALUES ('after')")
	require.NoError(t, err)

	reader, err := writer.BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true})
	require.NoError(t, err)
	t.Cleanup(func() { _ = reader.Rollback() })
	var count int
	require.NoError(t, reader.QueryRow("SELECT COUNT(*) FROM t").Scan(&count))
	require.Equal(t, 2, count)
	require.NoError(t, RestoreBackup(path, backup))

	require.Equal(t, 1, countRows(t, writer, "t"))
	require.NoError(t, reader.QueryRow("SELECT COUNT(*) FROM t").Scan(&count))
	require.Equal(t, 2, count)
	require.NoError(t, reader.Rollback())
}

func TestRestoreRecoversMissingAndCorruptDestinations(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "original.db")
	writer := openWALTestDB(t, source)
	_, err := writer.Exec("INSERT INTO t (v) VALUES ('keep')")
	require.NoError(t, err)
	backup, err := CreateBackup(source)
	require.NoError(t, err)

	missing := filepath.Join(root, "missing.db")
	require.NoError(t, RestoreBackup(missing, backup))
	require.Equal(t, 1, countRows(t, openBackupSnapshotFixture(t, missing), "t"))

	corrupt := filepath.Join(root, "corrupt #%.db")
	badBytes := []byte("invalid SQLite destination")
	require.NoError(t, os.WriteFile(corrupt, badBytes, 0o600))
	require.NoError(t, os.Chmod(corrupt, 0o640))
	corruptInfo, err := os.Stat(corrupt)
	require.NoError(t, err)
	sidecar := corrupt + "-shm"
	require.NoError(t, os.WriteFile(sidecar, []byte("an unverified sidecar"), 0o600))
	require.Error(t, RestoreBackup(corrupt, backup))
	stillCorrupt, err := os.ReadFile(corrupt)
	require.NoError(t, err)
	require.Equal(t, badBytes, stillCorrupt)
	require.FileExists(t, sidecar)

	require.NoError(t, os.Remove(sidecar))
	require.NoError(t, RestoreBackup(corrupt, backup))
	restoredInfo, err := os.Stat(corrupt)
	require.NoError(t, err)
	require.Equal(t, corruptInfo.Mode().Perm(), restoredInfo.Mode().Perm())
	require.Equal(t, 1, countRows(t, openBackupSnapshotFixture(t, corrupt), "t"))
}

func TestBackupFailureLeavesNoPublishedOrStagedFile(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "invalid.db")
	original := []byte("invalid SQLite source")
	require.NoError(t, os.WriteFile(path, original, 0o600))
	before, err := os.ReadDir(root)
	require.NoError(t, err)
	backup, err := CreateBackup(path)
	require.Error(t, err)
	require.Empty(t, backup)
	after, err := os.ReadDir(root)
	require.NoError(t, err)
	require.Len(t, after, len(before))
	require.Equal(t, before[0].Name(), after[0].Name())
	content, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, original, content)
}

func TestRestoreKeepsLiveSymlinkAndRefusesCorruptSymlinkReplacement(t *testing.T) {
	root := t.TempDir()
	live := filepath.Join(root, "actual #%.db")
	writer := openWALTestDB(t, live)
	_, err := writer.Exec("INSERT INTO t (v) VALUES ('before')")
	require.NoError(t, err)
	alias := filepath.Join(root, "alias.db")
	if err := os.Symlink(live, alias); err != nil {
		t.Skipf("workspace symlink unavailable: %v", err)
	}
	backup, err := CreateBackup(alias)
	require.NoError(t, err)
	_, err = writer.Exec("INSERT INTO t (v) VALUES ('after')")
	require.NoError(t, err)
	require.NoError(t, RestoreBackup(alias, backup))
	require.True(t, backupFixtureLinksSameFile(t, alias, live))
	require.Equal(t, 1, countRows(t, writer, "t"))

	broken := filepath.Join(root, "broken.db")
	const invalid = "invalid SQLite destination"
	require.NoError(t, os.WriteFile(broken, []byte(invalid), 0o600))
	brokenAlias := filepath.Join(root, "broken-alias.db")
	require.NoError(t, os.Symlink(broken, brokenAlias))
	require.Error(t, RestoreBackup(brokenAlias, backup))
	require.True(t, backupFixtureLinksSameFile(t, brokenAlias, broken))
	contents, err := os.ReadFile(broken)
	require.NoError(t, err)
	require.Equal(t, invalid, string(contents))
}

func backupFixtureLinksSameFile(t *testing.T, alias, target string) bool {
	t.Helper()
	link, err := os.Lstat(alias)
	require.NoError(t, err)
	actual, err := os.Stat(alias)
	require.NoError(t, err)
	expected, err := os.Stat(target)
	require.NoError(t, err)
	return link.Mode()&os.ModeSymlink != 0 && os.SameFile(actual, expected)
}

func TestBackupCopyThroughDirectoryAliasKeepsRequestedOutputPath(t *testing.T) {
	root := t.TempDir()
	physical := filepath.Join(root, "physical")
	require.NoError(t, os.Mkdir(physical, 0o700))
	alias := filepath.Join(root, "alias")
	if err := os.Symlink(physical, alias); err != nil {
		t.Skipf("workspace symlink unavailable: %v", err)
	}
	live := filepath.Join(physical, "live.db")
	writer := openWALTestDB(t, live)
	_, err := writer.Exec("INSERT INTO t (v) VALUES ('before')")
	require.NoError(t, err)

	aliasedLive := filepath.Join(alias, "live.db")
	backup, err := CreateBackup(aliasedLive)
	require.NoError(t, err)
	require.Equal(t, alias, filepath.Dir(backup))
	_, err = writer.Exec("INSERT INTO t (v) VALUES ('after')")
	require.NoError(t, err)
	require.NoError(t, RestoreBackup(aliasedLive, backup))
	require.Equal(t, 1, countRows(t, writer, "t"))
	require.True(t, backupFixtureLinksSameFile(t, alias, physical))
}

func TestBackupRefusesSeparateAliasSidecars(t *testing.T) {
	root := t.TempDir()
	live := filepath.Join(root, "live.db")
	writer := openWALTestDB(t, live)
	_, err := writer.Exec("INSERT INTO t (v) VALUES ('before')")
	require.NoError(t, err)
	backup, err := CreateBackup(live)
	require.NoError(t, err)
	_, err = writer.Exec("INSERT INTO t (v) VALUES ('after')")
	require.NoError(t, err)

	alias := filepath.Join(root, "alias.db")
	if err := os.Symlink(live, alias); err != nil {
		t.Skipf("workspace symlink unavailable: %v", err)
	}
	sidecar := alias + "-wal"
	require.NoError(t, os.WriteFile(sidecar, []byte("separate alias sidecar"), 0o600))
	got, err := CreateBackup(alias)
	require.Empty(t, got)
	require.ErrorContains(t, err, "separate sidecar")
	require.ErrorContains(t, RestoreBackup(alias, backup), "separate sidecar")
	require.Equal(t, 2, countRows(t, writer, "t"))
	require.True(t, backupFixtureLinksSameFile(t, alias, live))
	contents, err := os.ReadFile(sidecar)
	require.NoError(t, err)
	require.Equal(t, "separate alias sidecar", string(contents))
}

func TestBackupDoesNotCreateMissingOrDanglingSource(t *testing.T) {
	root := t.TempDir()
	missing := filepath.Join(root, "missing.db")
	backup, err := CreateBackup(missing)
	require.ErrorIs(t, err, os.ErrNotExist)
	require.Empty(t, backup)
	require.NoFileExists(t, missing)

	alias := filepath.Join(root, "dangling.db")
	if err := os.Symlink(missing, alias); err != nil {
		t.Skipf("workspace symlink unavailable: %v", err)
	}
	live := filepath.Join(root, "live.db")
	openWALTestDB(t, live)
	backup, err = CreateBackup(live)
	require.NoError(t, err)
	require.ErrorIs(t, RestoreBackup(alias, backup), os.ErrNotExist)
	require.NoFileExists(t, missing)
	info, err := os.Lstat(alias)
	require.NoError(t, err)
	require.NotZero(t, info.Mode()&os.ModeSymlink)
}
