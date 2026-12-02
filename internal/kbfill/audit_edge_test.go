package kbfill_test

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"codenerd/internal/kbfill"
	"github.com/mattn/go-sqlite3"
)

func TestAuditUsesSQLiteTableAndValueKinds(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`
		CREATE VIRTUAL TABLE search USING fts4(body);
		CREATE TABLE search_notes (whitespace TEXT, blob BLOB, json TEXT, other TEXT);
		INSERT INTO search_notes VALUES (char(9,13,160), X'5B5D', '[ ]', 'nullish');
		CREATE TABLE sqliteNotes (body TEXT, generated TEXT GENERATED ALWAYS AS (body) VIRTUAL);
		INSERT INTO sqliteNotes (body) VALUES ('');
		CREATE TEMP TABLE sqliteNotes(body TEXT);
		INSERT INTO temp.sqliteNotes VALUES ('filled');
	`); err != nil {
		t.Fatal(err)
	}
	gaps, err := auditInTransaction(t.Context(), db, kbfill.Spec{Name: "fixture"})
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, gap := range gaps {
		keys = append(keys, gap.Key())
	}
	want := []string{"fixture search_notes.json never_written", "fixture search_notes.whitespace never_written", "fixture sqliteNotes.body never_written", "fixture sqliteNotes.generated never_written"}
	if !reflect.DeepEqual(keys, want) {
		t.Fatalf("audit = %v, want %v", keys, want)
	}
}

func BenchmarkAuditRepresentativeKB(b *testing.B) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		b.Fatal(err)
	}
	defer db.Close()
	var columns, values []string
	for i := range 24 {
		columns = append(columns, fmt.Sprintf("col%d TEXT", i))
		values = append(values, "'ordinary knowledge entry'")
	}
	query := "CREATE TABLE knowledge_fixture (" + strings.Join(columns, ",") + "); " +
		"WITH RECURSIVE tally(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM tally WHERE n < 2048) " +
		"INSERT INTO knowledge_fixture SELECT " + strings.Join(values, ",") + " FROM tally"
	if _, err := db.Exec(query); err != nil {
		b.Fatal(err)
	}
	spec := kbfill.Spec{Name: "benchmark"}
	b.ReportAllocs()
	for b.Loop() {
		gaps, err := auditInTransaction(b.Context(), db, spec)
		if err != nil || len(gaps) != 0 {
			b.Fatalf("audit = %v, %v", gaps, err)
		}
	}
}

func TestAuditUsesOneSQLiteRevision(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.db")
	dsn := "file:" + filepath.ToSlash(path) + "?_journal_mode=WAL"
	writer, err := sql.Open("sqlite3", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	if _, err := writer.Exec(`
		CREATE TABLE a_trigger (body TEXT);
		INSERT INTO a_trigger VALUES ('initial');
		CREATE TABLE z_target (body TEXT);
		INSERT INTO z_target VALUES ('');
	`); err != nil {
		t.Fatal(err)
	}
	var updated bool
	driverName := "kbfill-witness:" + path
	sql.Register(driverName, &sqlite3.SQLiteDriver{ConnectHook: func(conn *sqlite3.SQLiteConn) error {
		return conn.RegisterFunc("commit_replacement", func(_ string) (int, error) {
			if !updated {
				if _, err := writer.Exec("UPDATE z_target SET body = 'committed'"); err != nil {
					return 0, err
				}
				updated = true
			}
			return 0, nil
		}, false)
	}})
	reader, err := sql.Open(driverName, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	spec := kbfill.Spec{Name: "revision", Tables: map[string]kbfill.Table{
		"a_trigger": {Filler: "commit_replacement(body)"},
	}}
	gaps, err := auditInTransaction(t.Context(), reader, spec)
	if err != nil {
		t.Fatal(err)
	}
	if !updated || len(gaps) != 1 || gaps[0].Key() != "revision z_target.body never_written" {
		t.Fatalf("audit during replacement = %v, replacement committed = %t", gaps, updated)
	}
	gaps, err = auditInTransaction(t.Context(), reader, spec)
	if err != nil || len(gaps) != 0 {
		t.Fatalf("audit after replacement = %v, %v", gaps, err)
	}
}
