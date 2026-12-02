package jsonl

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func openLog(t *testing.T, path string) *Appender {
	t.Helper()
	log, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = log.Close() })
	return log
}

func recordSize(v rec) int64 {
	line, _ := json.Marshal(v)
	return int64(len(line) + 1)
}

func assertRecords(t *testing.T, path string, damaged int, want ...int) {
	t.Helper()
	rows, gotDamaged, err := Read[rec](path)
	if err != nil || gotDamaged != damaged || len(rows) != len(want) {
		t.Fatalf("read %d records, damaged %d, %v; want %v, damaged %d", len(rows), gotDamaged, err, want, damaged)
	}
	for i, row := range rows {
		if row.N != want[i] {
			t.Fatalf("record %d has N=%d, want %d", i, row.N, want[i])
		}
	}
}

func TestIndependentWritersRotateTheCurrentGeneration(t *testing.T) {
	path := tempLog(t)
	a, b := openLog(t, path), openLog(t, path)
	for _, log := range []*Appender{a, b} {
		log.SetMaxBytes(2 * recordSize(rec{N: 1}))
	}
	for i, log := range []*Appender{a, a, b, a, b, b} {
		log.Append(rec{N: i + 1})
	}
	assertRecords(t, path, 0, 3, 4, 5, 6)
}

func TestAppendResynchronizesAfterInterruptedRecord(t *testing.T) {
	for _, tc := range []struct {
		name, tail string
		want       []int
		damaged    int
	}{
		{"torn tail", `{"n":`, []int{1, 3}, 1},
		{"complete unframed tail", `{"n":2}`, []int{1, 2, 3}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := tempLog(t)
			a := openLog(t, path)
			a.Append(rec{N: 1})
			f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.WriteString(tc.tail); err != nil {
				_ = f.Close()
				t.Fatal(err)
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
			a.Append(rec{N: 3})
			assertRecords(t, path, tc.damaged, tc.want...)
		})
	}
}

func TestRotationFailureDoesNotWedgeAppender(t *testing.T) {
	path := tempLog(t)
	a := openLog(t, path)
	a.SetMaxBytes(recordSize(rec{N: 1}))
	a.Append(rec{N: 1})
	if err := os.Mkdir(path+".1", 0o755); err != nil {
		t.Fatal(err)
	}
	a.Append(rec{N: 2})
	if n, err := a.Failures(); n != 1 || err == nil || a.Dropped() != 0 {
		t.Fatalf("failed rotation counted as a drop: failures %d, %v, dropped %d", n, err, a.Dropped())
	}
	if err := os.Remove(path + ".1"); err != nil {
		t.Fatal(err)
	}
	a.Append(rec{N: 3})
	assertRecords(t, path, 0, 1, 3)
}

func TestOpenSnapshotSurvivesRotationAndLaterAppends(t *testing.T) {
	path := tempLog(t)
	a := openLog(t, path)
	a.SetMaxBytes(2 * recordSize(rec{N: 1}))
	for i := 1; i <= 3; i++ {
		a.Append(rec{N: i})
	}
	snapshot, err := openSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	defer closeSnapshot(snapshot)
	a.Append(rec{N: 4})
	a.Append(rec{N: 5})
	assertRecords(t, path, 0, 3, 4, 5)
	var old []rec
	for _, g := range snapshot {
		old, _, err = readLines(old, io.LimitReader(g.handle, g.size))
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(old) != 3 || old[0].N != 1 || old[1].N != 2 || old[2].N != 3 {
		t.Fatalf("snapshot changed: %+v", old)
	}
}

func TestReadLargeAndImproperlyFramedRecords(t *testing.T) {
	path := tempLog(t)
	a := openLog(t, path)
	a.Append(rec{N: 1, Text: strings.Repeat("x", 128<<10)})
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("{\"n\":2}{\"n\":3}\n{\"n\":4}\n"); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	assertRecords(t, path, 1, 1, 4)
}

func TestRelativeAppenderStaysInOriginalDirectory(t *testing.T) {
	original, next := t.TempDir(), t.TempDir()
	t.Chdir(original)
	a := openLog(t, "history.jsonl")
	a.SetMaxBytes(recordSize(rec{N: 1}))
	a.Append(rec{N: 1})
	t.Chdir(next)
	a.Append(rec{N: 2})

	assertRecords(t, filepath.Join(original, "history.jsonl"), 0, 1, 2)
	assertRecords(t, filepath.Join(next, "history.jsonl"), 0)
}

func TestReadMissingLogWithDirectoryChainAndFileAncestor(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "existing-file")
	if err := os.WriteFile(file, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if records, damaged, err := Read[rec](filepath.Join(root, "missing", "nested", "data.jsonl")); err != nil || len(records) != 0 || damaged != 0 {
		t.Fatalf("missing directory-only chain: records %v, damaged %d, error %v", records, damaged, err)
	}
	if _, _, err := Read[rec](filepath.Join(file, "missing", "nested", "data.jsonl")); err == nil {
		t.Fatal("a non-directory ancestor was treated as an empty log")
	}
}
