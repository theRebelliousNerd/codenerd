package factsnap

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"codenerd/internal/types"
)

func TestLegacyJSONDirect(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "facts.json")
	want := []types.Fact{
		{Predicate: "p1", Args: []any{"a", "b"}},
		{Predicate: "p2", Args: []any{"c"}},
	}
	data, _ := json.Marshal(want)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}

	got, err := Read(path)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if len(got) != 2 || got[0].Predicate != "p1" || got[1].Predicate != "p2" {
		t.Errorf("legacy JSON round-trip mismatch: %+v", got)
	}

	// Missing file and malformed JSON both return errors (not panics).
	if _, err := Read(filepath.Join(dir, "missing.json")); err == nil {
		t.Error("missing file should error")
	}
	bad := filepath.Join(dir, "bad.json")
	_ = os.WriteFile(bad, []byte("{not json"), 0o644)
	if _, err := Read(bad); err == nil {
		t.Error("malformed JSON should error")
	}
}

func TestLegacyJSONPreservesExactIntegerArguments(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.json")
	data := []byte(`[{"predicate":"legacy_identity","args":[1786773933859876776,2.5]}]`)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	rows, err := Read(path)
	if err != nil || len(rows) != 1 {
		t.Fatalf("legacy import returned %v, %v", rows, err)
	}
	if got := rows[0].Args[0]; got != int64(1786773933859876776) {
		t.Errorf("legacy integer argument became %v (%T)", got, got)
	}
	if got := rows[0].Args[1]; got != 2.5 {
		t.Errorf("legacy fraction became %v (%T)", got, got)
	}
}
