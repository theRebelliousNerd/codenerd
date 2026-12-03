//go:build windows

package store

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/sys/windows"
)

func TestBackupUsesPhysicalWALForShortDatabaseFilename(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	live := filepath.Join(root, "actual sqlite backup workspace.db")
	writer := openWALTestDB(t, live)
	_, err = writer.Exec("INSERT INTO t (v) VALUES ('before')")
	require.NoError(t, err)

	alias := sqliteFixtureShortFilename(t, live)

	backup, err := CreateBackup(alias)
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(backup, alias+".backup_"))
	require.Equal(t, 1, countRows(t, openBackupSnapshotFixture(t, backup), "t"))
	_, err = writer.Exec("INSERT INTO t (v) VALUES ('after')")
	require.NoError(t, err)
	require.NoError(t, RestoreBackup(alias, backup))
	require.Equal(t, 1, countRows(t, writer, "t"))
}

func TestOwnedSQLiteConsumersSharePhysicalWALThroughShortFilename(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	live := filepath.Join(root, "actual owned workspace database.db")
	writer := newOwnedSQLiteWALFixture(t, live)
	assertOwnedSQLiteWALThroughAlias(t, sqliteFixtureShortFilename(t, live), writer)
}

func sqliteFixtureShortFilename(t *testing.T, live string) string {
	t.Helper()
	input, err := windows.UTF16PtrFromString(live)
	require.NoError(t, err)
	var short [32768]uint16
	n, err := windows.GetShortPathName(input, &short[0], uint32(len(short)))
	if err != nil || n >= uint32(len(short)) {
		t.Skipf("short filename unavailable: %v", err)
	}
	alias := windows.UTF16ToString(short[:n])
	if strings.EqualFold(filepath.Base(alias), filepath.Base(live)) {
		t.Skip("filesystem does not provide a distinct 8.3 database filename")
	}
	return alias
}
