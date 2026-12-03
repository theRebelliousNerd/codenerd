package main

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestReadCommittedPredicates_UsesLiteralPercentFilename(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "corpus%23control.db")
	for file, name := range map[string]string{
		filepath.Join(dir, "corpus#control.db"): "decoy",
		path:                                    "literal",
	} {
		db, err := sql.Open("sqlite3", file)
		require.NoError(t, err)
		_, err = db.Exec(`CREATE TABLE predicates(name TEXT, arity INTEGER, type TEXT)`)
		require.NoError(t, err)
		_, err = db.Exec(`INSERT INTO predicates VALUES(?, 1, 'EDB')`, name)
		require.NoError(t, err)
		require.NoError(t, db.Close())
	}
	got, err := readCommittedPredicates(path)
	require.NoError(t, err)
	require.Equal(t, map[predicateKey]struct{}{{Name: "literal", Arity: 1, Type: "EDB"}: {}}, got)
}
