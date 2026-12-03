package main

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// The full-content view (deep_query.go, once a separate `go run` script) is
// reached through the command's own arguments.
func TestRunDispatchesEveryMode(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "kb.db")
	deterministicMakeKB(t, db, true, true)

	cases := []struct {
		args       []string
		code       int
		want, deny []string
	}{
		{[]string{db}, 0, []string{"Tables:", "Sample data:"}, []string{"(Full Content"}},
		{[]string{db, "--deep"}, 0, []string{"KNOWLEDGE ATOMS (Full Content)", "VECTORS (Full Content with Metadata)", "META: meta-alpha"}, nil},
		{[]string{db, "--atoms"}, 0, []string{"KNOWLEDGE ATOMS (Full Content)", "concept-alpha (90%)"}, []string{"VECTORS (Full"}},
		{[]string{db, "--vectors"}, 0, []string{"VECTORS (Full Content with Metadata)"}, []string{"KNOWLEDGE ATOMS (Full"}},
		{[]string{db, "--bogus"}, 2, []string{`unknown option "--bogus"`, "Usage: query-kb"}, nil},
		{[]string{db, "--deep", "extra"}, 2, []string{"Usage: query-kb"}, nil},
	}
	for _, tc := range cases {
		var out bytes.Buffer
		if code := run(tc.args, &out); code != tc.code {
			t.Fatalf("run %v = %d, want %d\n%s", tc.args, code, tc.code, out.String())
		}
		for _, s := range tc.want {
			if !strings.Contains(out.String(), s) {
				t.Fatalf("run %v output lacks %q:\n%s", tc.args, s, out.String())
			}
		}
		for _, s := range tc.deny {
			if strings.Contains(out.String(), s) {
				t.Fatalf("run %v output has %q:\n%s", tc.args, s, out.String())
			}
		}
	}
}

// With no argument the command samples every shard database, one whole
// report per database, and skips other files.
func TestSampleShardDBsReportsEachDatabaseWhole(t *testing.T) {
	dir := t.TempDir()
	deterministicMakeKB(t, filepath.Join(dir, "a.db"), true, false)
	deterministicMakeKB(t, filepath.Join(dir, "b.db"), true, false)
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if code := sampleShardDBs(dir, &out); code != 0 {
		t.Fatalf("code %d:\n%s", code, out.String())
	}
	got := out.String()
	if strings.Count(got, "=== a.db ===") != 1 || strings.Count(got, "=== b.db ===") != 1 || strings.Contains(got, "notes.txt") {
		t.Fatalf("reports:\n%s", got)
	}
	for _, header := range []string{"=== a.db ===", "=== b.db ==="} {
		report := got[strings.Index(got, header):]
		if next := strings.Index(report[len(header):], "\n=== "); next >= 0 {
			report = report[:len(header)+next]
		}
		if !strings.Contains(report, "Tables:") || !strings.Contains(report, "Sample data:") {
			t.Fatalf("report %s is not whole:\n%s", header, report)
		}
	}
	out.Reset()
	if code := sampleShardDBs(filepath.Join(dir, "missing"), &out); code != 1 || !strings.Contains(out.String(), "Error reading shards dir") {
		t.Fatalf("missing dir: code %d, %q", code, out.String())
	}
}

func TestRunFailsOnMissingOrPartialInputAndPreservesOtherShards(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "never-created.db")
	for _, args := range [][]string{{missing}, {missing, "--deep"}, {missing, "--atoms"}, {missing, "--vectors"}} {
		var out bytes.Buffer
		if run(args, &out) != 1 {
			t.Fatalf("missing input accepted: %v: %s", args, out.String())
		}
		if _, err := os.Stat(missing); !os.IsNotExist(err) {
			t.Fatalf("diagnostic created %s: %v", missing, err)
		}
	}
	bad := filepath.Join(dir, "a.db")
	if err := os.WriteFile(bad, []byte("damaged"), 0600); err != nil {
		t.Fatal(err)
	}
	good := filepath.Join(dir, "b.db")
	deterministicMakeKB(t, good, true, true)
	if err := os.Mkdir(filepath.Join(dir, "skip.db"), 0700); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if code := sampleShardDBs(dir, &out); code != 1 {
		t.Fatalf("incomplete samples returned %d", code)
	}
	badHeader, goodHeader := strings.Index(out.String(), "=== a.db ==="), strings.Index(out.String(), "=== b.db ===")
	if badHeader < 0 || goodHeader <= badHeader || !strings.Contains(out.String()[goodHeader:], "concept-alpha") || strings.Contains(out.String(), "skip.db") {
		t.Fatalf("expected corrupt shard then complete healthy shard: %s", out.String())
	}
	db := pinOpenAndSeed(t, good)
	if _, err := db.Exec("UPDATE knowledge_atoms SET confidence = NULL"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if code := run([]string{good, "--deep"}, &out); code != 1 || !strings.Contains(out.String(), "Error scanning atom") || !strings.Contains(out.String(), "META: meta-alpha") {
		t.Fatalf("partial report: code %d: %s", code, out.String())
	}
}

func TestDeepVectorPreviewCountsAllOmittedRows(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kb.db")
	db := pinOpenAndSeed(t, path)
	if _, err := db.Exec("CREATE TABLE vectors (id INTEGER PRIMARY KEY,content TEXT,metadata TEXT)"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<73) INSERT INTO vectors SELECT i,printf('vector-%d',i),'{}' FROM n"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if code := run([]string{path, "--vectors"}, &out); code != 0 || !strings.Contains(out.String(), "23 more vectors") || !strings.Contains(out.String(), "Total vectors: 73") || strings.Contains(out.String(), "vector-51") {
		t.Fatalf("preview: code %d: %s", code, out.String())
	}
	db = deterministicOpenSQLite(t, path)
	if _, err := db.Exec("UPDATE vectors SET content=NULL WHERE id=1"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if code := run([]string{path, "--vectors"}, &out); code != 1 || !strings.Contains(out.String(), "23 more vectors beyond the preview (displayed 49 of the first 50)") {
		t.Fatalf("partial preview: code %d: %s", code, out.String())
	}
}

func TestRunReadsLiteralDatabaseFilename(t *testing.T) {
	dir := t.TempDir()
	plain := filepath.Join(dir, "seed.db")
	deterministicMakeKB(t, plain, true, true)
	name := "café # %25 +.db"
	if runtime.GOOS != "windows" {
		name = "f?mode=rwc#" + name
	}
	target := filepath.Join(dir, name)
	if err := os.Rename(plain, target); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	for _, filename := range []string{target, name} {
		for _, args := range [][]string{{filename}, {filename, "--deep"}} {
			var out bytes.Buffer
			if code := run(args, &out); code != 0 || !strings.Contains(out.String(), "concept-alpha") {
				t.Fatalf("%v: exit %d, wrong database:\n%s", args, code, out.String())
			}
		}
	}
	db, err := openQueryDB(name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("DELETE FROM knowledge_atoms"); err == nil {
		t.Error("diagnostic connection accepted a write")
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != name {
		t.Fatalf("unexpected directory entries after diagnostics: %v", entries)
	}
}

type updateAfterReportLine struct {
	bytes.Buffer
	after func()
}

func (w *updateAfterReportLine) Write(p []byte) (int, error) {
	if w.after != nil && bytes.Contains(p, []byte("[1] alpha")) {
		after := w.after
		w.after = nil
		after()
	}
	return w.Buffer.Write(p)
}

func TestDeepVectorPreviewAndCountUseOneSnapshot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kb.db")
	deterministicMakeKB(t, path, true, true)
	writer := deterministicOpenSQLite(t, path)
	if _, err := writer.Exec("PRAGMA journal_mode=WAL"); err != nil {
		t.Fatal(err)
	}
	out := &updateAfterReportLine{after: func() {
		if _, err := writer.Exec("WITH RECURSIVE n(i) AS (VALUES(3) UNION ALL SELECT i+1 FROM n WHERE i<73) INSERT INTO vectors SELECT i, 'later', '{}' FROM n"); err != nil {
			t.Fatalf("commit concurrent revision: %v", err)
		}
	}}
	if code := run([]string{path, "--vectors"}, out); code != 0 || out.after != nil || strings.Contains(out.String(), "73") {
		t.Fatalf("expected only the initial revision in preview and total: code %d, %s", code, out.String())
	}
	out.Reset()
	if code := run([]string{path, "--vectors"}, out); code != 0 || !strings.Contains(out.String(), "Total vectors: 73") {
		t.Fatalf("expected later read to observe new revision: code %d, %s", code, out.String())
	}
}

func TestRunFollowsPhysicalWALThroughDatabaseAlias(t *testing.T) {
	root := t.TempDir()
	physical := filepath.Join(root, "live knowledge.db")
	deterministicMakeKB(t, physical, true, false)
	writer := pinOpenAndSeed(t, physical)
	t.Cleanup(func() {
		if err := writer.Close(); err != nil {
			t.Error(err)
		}
	})
	var mode string
	if err := writer.QueryRow("PRAGMA journal_mode=WAL").Scan(&mode); err != nil || mode != "wal" {
		t.Fatalf("set WAL: mode %q, error %v", mode, err)
	}
	if _, err := writer.Exec("INSERT INTO knowledge_atoms (concept, content, confidence) VALUES ('held-wal-marker', 'uncheckpointed text', 0.8)"); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(physical + "-wal"); err != nil || info.Size() == 0 {
		t.Fatalf("writer has no committed WAL frames: %v", err)
	}
	alias := filepath.Join(root, "alias.db")
	if err := os.Symlink(physical, alias); err != nil {
		t.Skipf("workspace symlink unavailable: %v", err)
	}

	var report bytes.Buffer
	if code := run([]string{alias, "--atoms"}, &report); code != 0 || !strings.Contains(report.String(), "held-wal-marker (80%)") {
		t.Fatalf("read through alias: code %d, report %s", code, &report)
	}

	const conflicting = "an independent alias WAL"
	sidecar := alias + "-wal"
	if err := os.WriteFile(sidecar, []byte(conflicting), 0o600); err != nil {
		t.Fatal(err)
	}
	report.Reset()
	if code := run([]string{alias, "--atoms"}, &report); code != 1 || !strings.Contains(report.String(), "separate sidecar") {
		t.Fatalf("conflicting alias: code %d, report %s", code, &report)
	}
	if data, err := os.ReadFile(sidecar); err != nil || string(data) != conflicting {
		t.Fatalf("alias sidecar changed: %q / %v", data, err)
	}
	var marker string
	if err := writer.QueryRow("SELECT content FROM knowledge_atoms WHERE concept = 'held-wal-marker'").Scan(&marker); err != nil || marker != "uncheckpointed text" {
		t.Fatalf("physical writer changed: %q / %v", marker, err)
	}
}
