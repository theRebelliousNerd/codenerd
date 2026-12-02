package corpusoutput

import (
	"bytes"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"

	_ "github.com/mattn/go-sqlite3"
)

func TestBuildSQLitePreservesPreviousCorpusAndPublishesCleanReplacement(t *testing.T) {
	path := filepath.Join(t.TempDir(), "corpus.db")
	open := func(path string) (*sql.DB, error) {
		return sql.Open("sqlite3", path)
	}
	populate := func(value string, after error) func(*sql.DB) error {
		return func(db *sql.DB) error {
			if _, err := db.Exec("PRAGMA journal_mode=WAL; CREATE TABLE records (value TEXT NOT NULL)"); err != nil {
				return err
			}
			if _, err := db.Exec("INSERT INTO records VALUES (?)", value); err != nil {
				return err
			}
			return after
		}
	}
	ctx := t.Context()
	if err := BuildSQLite(ctx, path, open, populate("working", nil)); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	wantErr := errors.New("second build failed")
	if err := BuildSQLite(ctx, path, open, populate("not published", wantErr)); !errors.Is(err, wantErr) {
		t.Fatalf("got %v, want %v", err, wantErr)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(after, before) {
		t.Fatalf("failed build changed the previous corpus: %v", err)
	}
	if err := BuildSQLite(ctx, path, open, populate("ready", nil)); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil || len(entries) != 1 || entries[0].Name() != filepath.Base(path) {
		t.Fatalf("unexpected build or journal leftovers: %v, %v", entries, err)
	}
	db, err := open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var got string
	if err := db.QueryRow("SELECT value FROM records").Scan(&got); err != nil || got != "ready" {
		t.Fatalf("published corpus value=%q, error=%v", got, err)
	}
}

func TestPublishRejectsDestinationSidecarsWithoutPreparing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "seed.db")
	if err := os.WriteFile(path+"-wal", []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Publish(t.Context(), path, func(string) error {
		t.Fatal("prepare ran beside a destination with a WAL")
		return nil
	}); err == nil {
		t.Fatal("sidecar was ignored")
	}
}
