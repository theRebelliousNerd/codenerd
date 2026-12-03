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
		require.NoError(t, SetSchemaVersion(fixture, version))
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
