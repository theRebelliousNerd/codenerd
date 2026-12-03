package store

import (
	"context"
	"database/sql"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func storeLiteralSQLiteSuffix() string {
	if runtime.GOOS == "windows" {
		return "#%&copy"
	}
	return "?copy"
}

func storeFixtureSQLiteURI(path string) string {
	path = filepath.ToSlash(path)
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return (&url.URL{Scheme: "file", Path: path}).String()
}

func TestLocalStoreOpensLiteralDatabasePath(t *testing.T) {
	base := filepath.Join(t.TempDir(), "knowledge.db")
	target := base + storeLiteralSQLiteSuffix()
	for marker, path := range []string{base, target} {
		fixture, err := sql.Open("sqlite3", storeFixtureSQLiteURI(path))
		require.NoError(t, err)
		_, err = fixture.Exec("CREATE TABLE local_path_marker(value INTEGER); INSERT INTO local_path_marker VALUES (?)", marker)
		require.NoError(t, err)
		require.NoError(t, fixture.Close())
	}
	local, err := NewLocalStore(target)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, local.Close()) })
	var marker int
	require.NoError(t, local.GetDB().QueryRow("SELECT value FROM local_path_marker").Scan(&marker))
	require.Equal(t, 1, marker)
}

func TestLearnedCorpusStoreCreatesLiteralDatabasePath(t *testing.T) {
	base := filepath.Join(t.TempDir(), "learned.db")
	target := base + storeLiteralSQLiteSuffix()
	learned, err := NewLearnedCorpusStoreWithContext(t.Context(), target, nil)
	require.NoError(t, err)
	require.NoError(t, learned.Close())
	require.FileExists(t, target)
	_, err = os.Stat(base)
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestToolStoreCreatesLiteralDatabasePath(t *testing.T) {
	base := filepath.Join(t.TempDir(), "tools.db")
	target := base + storeLiteralSQLiteSuffix()
	tools, err := NewToolStore(target)
	require.NoError(t, err)
	require.NoError(t, tools.Close())
	require.FileExists(t, target)
	_, err = os.Stat(base)
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestLocalStorePreservesExplicitSQLiteDSN(t *testing.T) {
	const dsn = "file:local-store-explicit-test?mode=memory&cache=shared"
	local, err := NewLocalStore(dsn)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, local.Close()) })
	_, err = local.GetDB().ExecContext(context.Background(), "CREATE TABLE owned_dsn(value INTEGER); INSERT INTO owned_dsn VALUES (42)")
	require.NoError(t, err)

	control, err := sql.Open("sqlite3", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, control.Close()) })
	var value int
	require.NoError(t, control.QueryRow("SELECT value FROM owned_dsn").Scan(&value))
	require.Equal(t, 42, value)
}

func TestMigrationChecksLiteralDatabasePath(t *testing.T) {
	base := filepath.Join(t.TempDir(), "migration.db")
	target := base + storeLiteralSQLiteSuffix()
	for version, path := range map[int]string{CurrentSchemaVersion: base, CurrentSchemaVersion - 1: target} {
		fixture, err := sql.Open("sqlite3", storeFixtureSQLiteURI(path))
		require.NoError(t, err)
		require.NoError(t, setSchemaVersion(fixture, version))
		require.NoError(t, fixture.Close())
	}

	needed, version, err := CheckMigrationNeeded(target)
	require.NoError(t, err)
	require.True(t, needed)
	require.Equal(t, CurrentSchemaVersion-1, version)
	result, err := RunAllMigrations(target, CurrentSchemaVersion-1)
	require.NoError(t, err)
	require.Equal(t, CurrentSchemaVersion-1, result.FromVersion)

	needed, version, err = CheckMigrationNeeded(base)
	require.NoError(t, err)
	require.False(t, needed)
	require.Equal(t, CurrentSchemaVersion, version)
}

func TestBackupCheckpointsLiteralDatabasePath(t *testing.T) {
	base := filepath.Join(t.TempDir(), "backup.db")
	target := base + storeLiteralSQLiteSuffix()
	writer, err := sql.Open("sqlite3", storeFixtureSQLiteURI(target))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, writer.Close()) })
	_, err = writer.Exec("CREATE TABLE backup_marker(value INTEGER)")
	require.NoError(t, err)
	var journal string
	require.NoError(t, writer.QueryRow("PRAGMA journal_mode=WAL").Scan(&journal))
	require.Equal(t, "wal", journal)
	_, err = writer.Exec("INSERT INTO backup_marker VALUES (42)")
	require.NoError(t, err)
	require.FileExists(t, target+"-wal")

	backup, err := CreateBackup(target)
	require.NoError(t, err)
	copy, err := sql.Open("sqlite3", storeFixtureSQLiteURI(backup))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, copy.Close()) })
	var marker int
	require.NoError(t, copy.QueryRow("SELECT value FROM backup_marker").Scan(&marker))
	require.Equal(t, 42, marker)
	_, err = os.Stat(base)
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestOwnedSQLiteConsumersSharePhysicalWALThroughFileAlias(t *testing.T) {
	root := t.TempDir()
	physical := filepath.Join(root, "actual workspace.db")
	writer := newOwnedSQLiteWALFixture(t, physical)
	alias := filepath.Join(root, "workspace alias.db")
	if err := os.Symlink(physical, alias); err != nil {
		t.Skipf("workspace symlink unavailable: %v", err)
	}
	assertOwnedSQLiteWALThroughAlias(t, alias, writer)
	require.True(t, backupFixtureLinksSameFile(t, alias, physical))
}

func TestOwnedSQLiteConsumersRejectConflictingAliasSidecar(t *testing.T) {
	root := t.TempDir()
	physical := filepath.Join(root, "workspace.db")
	writer := newOwnedSQLiteWALFixture(t, physical)
	alias := filepath.Join(root, "alias.db")
	if err := os.Symlink(physical, alias); err != nil {
		t.Skipf("workspace symlink unavailable: %v", err)
	}
	sidecar := alias + "-wal"
	const sentinel = "independent alias sidecar"
	require.NoError(t, os.WriteFile(sidecar, []byte(sentinel), 0o600))
	consumer, err := NewLocalStore(alias)
	require.Nil(t, consumer)
	require.ErrorContains(t, err, "separate sidecar")
	_, _, err = CheckMigrationNeeded(alias)
	require.ErrorContains(t, err, "separate sidecar")
	_, err = RunAllMigrations(alias, CurrentSchemaVersion)
	require.ErrorContains(t, err, "separate sidecar")

	var marker string
	require.NoError(t, writer.GetDB().QueryRow("SELECT value FROM owned_wal_marker").Scan(&marker))
	require.Equal(t, "held in physical WAL", marker)
	preserved, err := os.ReadFile(sidecar)
	require.NoError(t, err)
	require.Equal(t, sentinel, string(preserved))
}

func TestOwnedSQLiteConsumersCreateMissingLeafThroughParentAlias(t *testing.T) {
	root := t.TempDir()
	physical := filepath.Join(root, "real-directory")
	require.NoError(t, os.Mkdir(physical, 0o700))
	alias := filepath.Join(root, "directory-alias")
	if err := os.Symlink(physical, alias); err != nil {
		t.Skipf("workspace symlink unavailable: %v", err)
	}
	missing := filepath.Join(alias, "missing.db")
	needed, version, err := CheckMigrationNeeded(missing)
	require.NoError(t, err)
	require.False(t, needed)
	require.Zero(t, version)
	require.NoFileExists(t, filepath.Join(physical, "missing.db"))
	created, err := NewLocalStore(missing)
	require.NoError(t, err)
	require.NoError(t, created.Close())
	require.FileExists(t, filepath.Join(physical, "missing.db"))
	require.True(t, backupFixtureLinksSameFile(t, alias, physical))

	dangling := filepath.Join(root, "dangling.db")
	target := filepath.Join(root, "absent.db")
	require.NoError(t, os.Symlink(target, dangling))
	created, err = NewLocalStore(dangling)
	require.Nil(t, created)
	require.ErrorIs(t, err, os.ErrNotExist)
	require.NoFileExists(t, target)
}

func TestCheckMigrationNeededKeepsOriginalJournalMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.db")
	db, err := sql.Open("sqlite3", storeFixtureSQLiteURI(path))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	require.NoError(t, setSchemaVersion(db, CurrentSchemaVersion))
	var journal string
	require.NoError(t, db.QueryRow("PRAGMA journal_mode=DELETE").Scan(&journal))
	require.Equal(t, "delete", journal)

	needed, version, err := CheckMigrationNeeded(path)
	require.NoError(t, err)
	require.False(t, needed)
	require.Equal(t, CurrentSchemaVersion, version)
	require.NoError(t, db.QueryRow("PRAGMA journal_mode").Scan(&journal))
	require.Equal(t, "delete", journal)
}

func newOwnedSQLiteWALFixture(t *testing.T, physical string) *LocalStore {
	t.Helper()
	writer, err := NewLocalStore(physical)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, writer.Close()) })
	db := writer.GetDB()
	var journal string
	require.NoError(t, db.QueryRow("PRAGMA journal_mode").Scan(&journal))
	require.Equal(t, "wal", journal)
	require.NoError(t, setSchemaVersion(db, CurrentSchemaVersion))
	_, err = db.Exec("CREATE TABLE owned_wal_marker(value TEXT)")
	require.NoError(t, err)
	_, err = db.Exec("PRAGMA wal_checkpoint(TRUNCATE)")
	require.NoError(t, err)
	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	_, err = tx.Exec("UPDATE schema_versions SET version = ?", CurrentSchemaVersion-1)
	require.NoError(t, err)
	_, err = tx.Exec("INSERT INTO owned_wal_marker VALUES ('held in physical WAL')")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
	require.FileExists(t, physical+"-wal")
	return writer
}

func assertOwnedSQLiteWALThroughAlias(t *testing.T, alias string, writer *LocalStore) {
	t.Helper()
	needed, version, err := CheckMigrationNeeded(alias)
	require.NoError(t, err)
	require.True(t, needed)
	require.Equal(t, CurrentSchemaVersion-1, version)
	migration, err := RunAllMigrations(alias, CurrentSchemaVersion-1)
	require.NoError(t, err)
	require.Equal(t, CurrentSchemaVersion-1, migration.FromVersion)

	reader, err := NewLocalStore(alias)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, reader.Close()) })
	var marker string
	require.NoError(t, reader.GetDB().QueryRow("SELECT value FROM owned_wal_marker").Scan(&marker))
	require.Equal(t, "held in physical WAL", marker)
	_, err = reader.GetDB().Exec("INSERT INTO owned_wal_marker VALUES ('written through alias')")
	require.NoError(t, err)
	require.NoError(t, writer.GetDB().QueryRow("SELECT value FROM owned_wal_marker ORDER BY rowid DESC LIMIT 1").Scan(&marker))
	require.Equal(t, "written through alias", marker)
}
