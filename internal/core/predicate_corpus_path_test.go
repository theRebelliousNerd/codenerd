package core

import (
	"database/sql"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
)

func writePredicateCorpusFixture(t *testing.T, dsn, name string) {
	t.Helper()
	db, err := sql.Open("sqlite3", dsn)
	require.NoError(t, err)
	defer db.Close()
	_, err = db.Exec(`CREATE TABLE predicates(name TEXT)`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO predicates VALUES(?)`, name)
	require.NoError(t, err)
}

func TestPredicateCorpusFromPath_IsReadOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "corpus.db")
	writePredicateCorpusFixture(t, path, "ordinary")
	corpus, err := NewPredicateCorpusFromPath(path)
	require.NoError(t, err)
	defer corpus.Close()
	require.True(t, corpus.IsDeclared("ordinary"))

	_, err = corpus.db.Exec(`INSERT INTO predicates VALUES('unexpected_write')`)
	var sqliteErr sqlite3.Error
	require.ErrorAs(t, err, &sqliteErr)
	require.Equal(t, sqlite3.ErrReadonly, sqliteErr.Code)
}

func TestPredicateCorpusFromPath_DoesNotCreateMissingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing.db")
	if corpus, err := NewPredicateCorpusFromPath(path); err == nil {
		defer corpus.Close()
		require.False(t, corpus.IsDeclared("ordinary"))
	}
	_, err := os.Stat(path)
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestPredicateCorpusFromPath_UsesLiteralFilename(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not permit ? in filenames")
	}
	t.Chdir(t.TempDir())
	writePredicateCorpusFixture(t, "corpus.db", "decoy")
	writePredicateCorpusFixture(t, "file:corpus.db%3Fliteral", "literal")
	corpus, err := NewPredicateCorpusFromPath("corpus.db?literal")
	require.NoError(t, err)
	defer corpus.Close()
	require.True(t, corpus.IsDeclared("literal"))
	require.False(t, corpus.IsDeclared("decoy"))
}
