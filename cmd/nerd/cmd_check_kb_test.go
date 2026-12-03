package main

import (
	"bytes"
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"codenerd/internal/kbfill"

	"github.com/mattn/go-sqlite3"
)

// check-kb names the unfilled fields of every shard-agent KB in the
// workspace: here a knowledge row with no source.
func TestCheckKBNamesAnUnfilledField(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	dir := filepath.Join(ws, ".nerd", "shards")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite3", filepath.Join(dir, "probe_knowledge.db"))
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`CREATE TABLE knowledge_atoms (concept TEXT, content TEXT, source TEXT)`,
		`INSERT INTO knowledge_atoms VALUES ('c', 'body', '')`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	_ = db.Close()

	reports, err := auditShardKBs(context.Background(), ws)
	if err != nil {
		t.Fatalf("auditShardKBs: %v", err)
	}
	var out bytes.Buffer
	n := printKBReports(&out, reports)
	if n == 0 || !strings.Contains(out.String(), "shard_agent_kb knowledge_atoms.source never_written") {
		t.Errorf("check-kb output (%d gaps):\n%s", n, out.String())
	}
}

// check-kb says what each KB knows by source, calls placeholder rows what
// they are, and shows every source attempt that did not acquire.
func TestCheckKBReportsKnowledgeBySourceAndSourceOutcomes(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	dir := filepath.Join(ws, ".nerd", "shards")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite3", filepath.Join(dir, "goexpert_knowledge.db"))
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`CREATE TABLE knowledge_atoms (concept TEXT, content TEXT, source TEXT)`,
		`INSERT INTO knowledge_atoms VALUES ('agent_identity', 'You are goexpert, a specialist agent in the codeNERD ecosystem.', 'baseline_seed')`,
		`INSERT INTO knowledge_atoms VALUES ('godoc/context@std', 'context at std ...', 'godoc/context@std')`,
		`INSERT INTO knowledge_atoms VALUES ('web/go/section_0', 'Use errgroup ...', 'web/openai')`,
		`CREATE TABLE knowledge_acquisitions (source TEXT, subject TEXT, status TEXT, atoms INTEGER, detail TEXT, attempted_at TEXT)`,
		`INSERT INTO knowledge_acquisitions VALUES ('web', 'go', 'acquired', 1, '', '2026-10-29T00:00:00Z')`,
		`INSERT INTO knowledge_acquisitions VALUES ('context7', 'go', 'failed', 0, 'context7 answered 429', '2026-10-29T00:00:00Z')`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	_ = db.Close()

	reports, err := auditShardKBs(context.Background(), ws)
	if err != nil {
		t.Fatalf("auditShardKBs: %v", err)
	}
	var out bytes.Buffer
	printKBReports(&out, reports)
	got := out.String()
	for _, want := range []string{
		"knowledge: godoc 1, placeholder 1, web/openai 1",
		"sources: 1 acquired, 1 failed",
		"context7 on go: failed: context7 answered 429",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("check-kb output lacks %q:\n%s", want, got)
		}
	}
}

func TestCheckKBReportUsesOneSQLiteRevision(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.db")
	dsn := "file:" + filepath.ToSlash(path) + "?_journal_mode=WAL"
	open := func(name string, checkpoint func(string) (string, error)) *sql.DB {
		t.Helper()
		driverName := "check-kb-" + name + ":" + path
		sql.Register(driverName, &sqlite3.SQLiteDriver{ConnectHook: func(conn *sqlite3.SQLiteConn) error {
			return conn.RegisterFunc("audit_checkpoint", checkpoint, true)
		}})
		db, err := sql.Open(driverName, dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		return db
	}

	writer := open("writer", func(body string) (string, error) { return body, nil })
	if _, err := writer.Exec(`
		CREATE TABLE a_checkpoint (body TEXT, generation TEXT GENERATED ALWAYS AS (audit_checkpoint(body)) VIRTUAL);
		INSERT INTO a_checkpoint (body) VALUES ('checkpoint');
		CREATE TABLE knowledge_atoms (concept TEXT, content TEXT, source TEXT);
		INSERT INTO knowledge_atoms VALUES ('c', 'known content', '');
		CREATE TABLE knowledge_acquisitions (source TEXT, subject TEXT, status TEXT, atoms INTEGER, detail TEXT);
		INSERT INTO knowledge_acquisitions VALUES ('godoc', 'c', 'unavailable', 0, 'offline');
	`); err != nil {
		t.Fatal(err)
	}
	committed := false
	reader := open("reader", func(body string) (string, error) {
		if !committed {
			tx, err := writer.BeginTx(t.Context(), nil)
			if err != nil {
				return "", err
			}
			defer tx.Rollback()
			if _, err := tx.ExecContext(t.Context(), `UPDATE knowledge_atoms SET source = 'godoc/c@std';
				UPDATE knowledge_acquisitions SET status = 'acquired', atoms = 1, detail = '';`); err != nil {
				return "", err
			}
			if err := tx.Commit(); err != nil {
				return "", err
			}
			committed = true
		}
		return body, nil
	})
	hasSourceGap := func(report kbReport) bool {
		for _, gap := range report.Gaps {
			if gap.Table == "knowledge_atoms" && gap.Column == "source" && gap.Kind == kbfill.GapNeverWritten {
				return true
			}
		}
		return false
	}
	report, err := auditShardKB(t.Context(), reader)
	if err != nil {
		t.Fatal(err)
	}
	if !committed || !hasSourceGap(report) || report.AtomsBySource["(none)"] != 1 || len(report.Outcomes) != 1 || report.Outcomes[0].Status != "unavailable" {
		t.Fatalf("report during update = %+v, update committed = %t", report, committed)
	}
	report, err = auditShardKB(t.Context(), reader)
	if err != nil {
		t.Fatal(err)
	}
	if hasSourceGap(report) || report.AtomsBySource["godoc"] != 1 || len(report.Outcomes) != 1 || report.Outcomes[0].Status != "acquired" {
		t.Fatalf("report after update = %+v", report)
	}
}

func TestCheckKBReadsLiteralShardDatabaseNames(t *testing.T) {
	ws := t.TempDir()
	dir := filepath.Join(ws, ".nerd", "shards")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	names := []string{"release#100%20_knowledge.db"}
	if runtime.GOOS != "windows" {
		names = append(names, "literal?name_knowledge.db")
	}
	for _, name := range names {
		// Create an ordinary SQLite file first. Rename it once closed so the
		// writer cannot interpret the fixture's target as SQLite URI syntax.
		plain := filepath.Join(dir, "fixture.db")
		db, err := sql.Open("sqlite3", plain)
		if err != nil {
			t.Fatal(err)
		}
		_, execErr := db.Exec(`CREATE TABLE knowledge_atoms (concept TEXT, content TEXT, source TEXT);
			INSERT INTO knowledge_atoms VALUES ('topic', 'source-backed body', 'repo/fixture')`)
		closeErr := db.Close()
		if execErr != nil {
			t.Fatal(execErr)
		}
		if closeErr != nil {
			t.Fatal(closeErr)
		}
		if err := os.Rename(plain, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}

	previousWorkspace := workspace
	workspace = ws
	t.Cleanup(func() { workspace = previousWorkspace })
	cmd := *checkKBCmd
	var output bytes.Buffer
	cmd.SetOut(&output)
	// The fixture omits unrelated tables, so the command should report gaps
	// while still printing the real knowledge read from each literal path.
	if err := cmd.RunE(&cmd, nil); err == nil || !strings.Contains(err.Error(), "knowledge-base gap(s)") {
		t.Errorf("expected the fixture's audit gaps, got %v\n%s", err, output.String())
	}
	for _, name := range names {
		if !strings.Contains(output.String(), name+": ") {
			t.Fatalf("literal database %q not reported:\n%s", name, output.String())
		}
	}
	if got := strings.Count(output.String(), "knowledge: repo 1"); got != len(names) {
		t.Errorf("read %d of %d expected databases:\n%s", got, len(names), output.String())
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != len(names) {
		t.Fatalf("read-only audit changed shard directory contents: %v", entries)
	}
}
