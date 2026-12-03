package main

import (
	"database/sql"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"codenerd/internal/sqlitepath"
	"codenerd/internal/store"
	"github.com/stretchr/testify/require"
)

func TestInitRestoreBackup_RestoresSelectedSnapshot(t *testing.T) {
	const child = "CODENERD_TEST_INIT_RESTORE_BACKUP_CHILD"
	if os.Getenv(child) == "1" {
		for i, arg := range os.Args {
			if arg == "--" {
				rootCmd.SetArgs(os.Args[i+1:])
				if err := rootCmd.Execute(); err != nil {
					fmt.Fprintln(os.Stderr, err)
					os.Exit(1)
				}
				os.Exit(0)
			}
		}
		t.Fatal("missing child CLI arguments")
	}
	for _, form := range []struct {
		name   string
		suffix string
	}{
		{name: "generated"},
		{name: "legacy", suffix: ".backup_20261109_154301"},
		{name: "numeric_suffix", suffix: ".backup_20261109_154301_15"},
		{name: "windows_suffix", suffix: ".backup_20261203_183153_B6XNMP64QMWJAZNYZ2PME45YGN"},
	} {
		t.Run(form.name, func(t *testing.T) {
			ws, destination, db := newInitRestoreBackupFixture(t)
			snapshot, err := store.CreateBackup(destination)
			require.NoError(t, err)
			arg := filepath.Base(snapshot)
			if form.suffix != "" {
				selected := destination + form.suffix
				require.NoError(t, os.Rename(snapshot, selected))
				snapshot = selected
				arg = filepath.Join(".nerd", "shards", filepath.Base(snapshot))
			}
			_, err = db.Exec("INSERT INTO witness VALUES ('newer')")
			require.NoError(t, err)
			out, err := runInitRestoreBackupCLI(t, ws, arg)
			require.NoError(t, err, "%s", out)
			require.Contains(t, out, "Restored "+destination)
			require.FileExists(t, snapshot)
			require.NoFileExists(t, filepath.Join(ws, ".nerd", "knowledge.db"))
			requireInitRestoreBackupValues(t, db, "snapshot")
		})
	}
}

func TestInitRestoreBackup_RejectsInvalidSelection(t *testing.T) {
	ws, destination, db := newInitRestoreBackupFixture(t)
	inside, err := store.CreateBackup(destination)
	require.NoError(t, err)
	outside := filepath.Join(t.TempDir(), filepath.Base(inside))
	require.NoError(t, os.Rename(inside, outside))
	// Keep valid snapshots of the same name in both directories. The
	// absolute outside selection must not fall back to the sibling name.
	contents, err := os.ReadFile(outside)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(inside, contents, 0600))
	const windowsName = "agent.db.backup_20261203_183153_HFV4AJMYNN26TOHJ4CU4AXBCUK"
	windowsOutside := filepath.Join(filepath.Dir(outside), windowsName)
	require.NoError(t, os.WriteFile(windowsOutside, contents, 0600))
	require.NoError(t, os.WriteFile(filepath.Join(filepath.Dir(inside), windowsName), contents, 0600))
	corrupt := destination + ".backup_20261109_154301_15"
	require.NoError(t, os.WriteFile(corrupt, []byte("not SQLite"), 0600))
	_, err = db.Exec("INSERT INTO witness VALUES ('newer')")
	require.NoError(t, err)

	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"missing argument", nil, "accepts 1 arg"},
		{"live database", []string{filepath.Base(destination)}, "invalid shard migration snapshot name"},
		{"impossible timestamp", []string{"agent.db.backup_20261509_154301"}, "invalid migration snapshot timestamp"},
		{"outside backup", []string{outside}, "must be in the workspace shard directory"},
		{"outside windows backup", []string{windowsOutside}, "must be in the workspace shard directory"},
		{"malformed suffix", []string{"agent.db.backup_20261109_154301_invalid!suffix"}, "invalid shard migration snapshot name"},
		{"missing database extension", []string{"agent.backup_20261203_183153_HFV4AJMYNN26TOHJ4CU4AXBCUK"}, "invalid shard migration snapshot name"},
		{"corrupt backup", []string{corrupt}, "restore migration snapshot"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := runInitRestoreBackupCLI(t, ws, tc.args...)
			require.Error(t, err, "%s", out)
			require.Contains(t, out, tc.want)
			require.NotContains(t, out, "Restored ")
			requireInitRestoreBackupValues(t, db, "newer,snapshot")
		})
	}
	check, err := os.ReadFile(inside)
	require.NoError(t, err)
	require.Equal(t, contents, check)
}

func runInitRestoreBackupCLI(t *testing.T, ws string, args ...string) (string, error) {
	t.Helper()
	cli := append([]string{"-test.run=^TestInitRestoreBackup_RestoresSelectedSnapshot$", "--", "--workspace", ws, "init", "restore-backup"}, args...)
	cmd := exec.CommandContext(t.Context(), os.Args[0], cli...)
	cmd.Env = append(os.Environ(), "CODENERD_TEST_INIT_RESTORE_BACKUP_CHILD=1")
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func newInitRestoreBackupFixture(t *testing.T) (string, string, *sql.DB) {
	t.Helper()
	ws := t.TempDir()
	shards := filepath.Join(ws, ".nerd", "shards")
	require.NoError(t, os.MkdirAll(shards, 0700))
	destination := filepath.Join(shards, "agent.db")
	dsn, err := sqlitepath.LiveURI(destination, "_journal_mode=WAL", true)
	require.NoError(t, err)
	db, err := sql.Open("sqlite3", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	db.SetMaxOpenConns(1)
	_, err = db.Exec("CREATE TABLE witness (value TEXT); INSERT INTO witness VALUES ('snapshot')")
	require.NoError(t, err)
	return ws, destination, db
}

func requireInitRestoreBackupValues(t *testing.T, db *sql.DB, want string) {
	t.Helper()
	var got string
	require.NoError(t, db.QueryRow("SELECT group_concat(value) FROM (SELECT value FROM witness ORDER BY value)").Scan(&got))
	require.Equal(t, want, got)
}
