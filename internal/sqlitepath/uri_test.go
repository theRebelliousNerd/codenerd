package sqlitepath

import (
	"database/sql"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	_ "github.com/mattn/go-sqlite3"
)

func TestURIOpensLiteralFile(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	names := []string{"café # %23 +.db", "nested/value %ff.db"}
	if runtime.GOOS != "windows" {
		names = append(names, "note.db?mode=ro", ":memory:", "file:fact.db")
	}
	if err := os.Mkdir("nested", 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			path := filepath.FromSlash(name)
			db := openFile(t, path, "mode=rwc")
			if _, err := db.Exec(`CREATE TABLE marker(value TEXT)`); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(`INSERT INTO marker VALUES(?)`, name); err != nil {
				t.Fatal(err)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(path); err != nil {
				t.Fatal(err)
			}
			db = openFile(t, filepath.Join(dir, path), "mode=ro")
			var got string
			if err := db.QueryRow(`SELECT value FROM marker`).Scan(&got); err != nil || got != name {
				t.Fatalf("read marker = %q, %v, want %q", got, err, name)
			}
			if _, err := db.Exec(`DELETE FROM marker`); err == nil {
				t.Fatal("read-only connection accepted a write")
			}
		})
	}
}

func openFile(t *testing.T, name, options string) *sql.DB {
	t.Helper()
	dsn, err := URI(name, options)
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite3", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestURIRejectsInvalidFilename(t *testing.T) {
	for _, name := range []string{"", "first.db\x00second.db"} {
		if dsn, err := URI(name, ""); dsn != "" || !errors.Is(err, fs.ErrInvalid) {
			t.Errorf("URI(%q) = %q, %v, want invalid filename", name, dsn, err)
		}
	}
	db := openFile(t, filepath.Join(t.TempDir(), "absent.db"), "mode=ro")
	if err := db.Ping(); err == nil {
		t.Fatal("opened a missing read-only database")
	}
}

func TestURIPreservesParentTraversalThroughSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX symlink traversal")
	}
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.MkdirAll("physical/child", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("physical/child", "link"); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"facts.db", "physical/facts.db"} {
		db := openFile(t, path, "mode=rwc")
		if _, err := db.Exec(`CREATE TABLE marker(value TEXT)`); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO marker VALUES(?)`, path); err != nil {
			t.Fatal(err)
		}
	}
	db := openFile(t, "link/../facts.db", "mode=ro")
	var got string
	if err := db.QueryRow(`SELECT value FROM marker`).Scan(&got); err != nil || got != "physical/facts.db" {
		t.Fatalf("read marker = %q, %v", got, err)
	}
}
