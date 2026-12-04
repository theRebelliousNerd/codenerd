package core

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"codenerd/internal/observation/precondition"
)

func TestRoutedEditHonorsTheReadPrecondition(t *testing.T) {
	vs, dir := permittedWriteStore(t)
	const name = "sample.txt"
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("first=red\nsecond=blue\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	route := func(id, action string, payload map[string]any) ActionResult {
		t.Helper()
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		permission := Fact{Predicate: "pending_action", Args: []any{id, MangleAtom("/" + action), path, string(raw), time.Now().Unix()}}
		if err := vs.kernel.Assert(permission); err != nil {
			t.Fatal(err)
		}
		defer vs.kernel.RetractFact(permission)
		result, err := vs.RouteActionResult(t.Context(), Fact{Predicate: "next_action", Args: []any{id, action, path, payload}})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	read := route("verified-read", "read_file", map[string]any{})
	handle, _ := read.Metadata["handle"].(string)
	if !read.Success || handle == "" {
		t.Fatalf("route did not mint a read handle: %+v", read)
	}
	const changed = "first=red\nsecond=cyan\n"
	if err := os.WriteFile(path, []byte(changed), 0o600); err != nil {
		t.Fatal(err)
	}
	result := route("stale-edit", "edit_file", map[string]any{"old": "red", "new": "green", precondition.Arg: handle})
	if result.Success || !strings.Contains(result.Error, "FAILED") {
		t.Fatalf("stale routed edit must refuse: %+v", result)
	}
	for _, fact := range result.FactsToAdd {
		if fact.Predicate == "file_edited" || fact.Predicate == "file_written" || fact.Predicate == "modified" {
			t.Fatalf("refused route emitted a write fact: %v", fact)
		}
	}
	malformed := route("malformed-handle", "edit_file", map[string]any{"old": "red", "new": "green", precondition.Arg: 12})
	if malformed.Success || !strings.Contains(malformed.Error, "string handle") {
		t.Fatalf("routed edit accepted an uncheckable precondition: %+v", malformed)
	}

	got, err := os.ReadFile(path)
	if err != nil || string(got) != changed {
		t.Fatalf("refused route changed source: %q, %v", got, err)
	}
	fresh := route("fresh-read", "read_file", map[string]any{})
	freshHandle, _ := fresh.Metadata["handle"].(string)
	if !fresh.Success || freshHandle == "" || freshHandle == handle {
		t.Fatalf("fresh read did not record current bytes: %+v", fresh)
	}
	retry := route("fresh-edit", "edit_file", map[string]any{"old": "red", "new": "green", precondition.Arg: freshHandle})
	if !retry.Success {
		t.Fatalf("checked retry failed: %+v", retry)
	}
	got, err = os.ReadFile(path)
	if err != nil || string(got) != "first=green\nsecond=cyan\n" {
		t.Fatalf("checked retry lost the current bytes: %q, %v", got, err)
	}

}
