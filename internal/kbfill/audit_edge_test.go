package kbfill_test

import (
	"database/sql"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"codenerd/internal/kbfill"
	_ "github.com/mattn/go-sqlite3"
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
	gaps, err := kbfill.Audit(t.Context(), db, kbfill.Spec{Name: "fixture"})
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
		gaps, err := kbfill.Audit(b.Context(), db, spec)
		if err != nil || len(gaps) != 0 {
			b.Fatalf("audit = %v, %v", gaps, err)
		}
	}
}
