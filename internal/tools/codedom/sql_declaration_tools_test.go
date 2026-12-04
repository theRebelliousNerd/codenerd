package codedom_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSQLDeclarationsThroughCodeDOMRegistry(t *testing.T) {
	const path = "migrations/schema.sql"
	const header = `CREATE TABLE "s.x"."old:item" (`
	const tail = "  id INTEGER);"
	const key = `"s.x"."old:item"`
	source := "-- leading café\r\n" + header + "\r" + tail + " SELECT id FROM reference_only;\r\n" +
		"CREATE TABLE [bad_vendor] (id INTEGER);\r\n"
	registry, root := structWorkspace(t, map[string]string{path: source})
	listing := run(t, registry, "get_elements", map[string]any{"path": path})
	for _, need := range []string{key, "table", "rev ", "unsupported SQL", "partial SQL declaration evidence"} {
		if !strings.Contains(listing, need) {
			t.Fatalf("missing %q in listing:\n%s", need, listing)
		}
	}
	element := run(t, registry, "get_element", map[string]any{"ref": path + ":" + key})
	if !strings.Contains(element, "2  "+header+"\n3  "+tail+"\n") || strings.ContainsAny(element, "\r") || strings.Contains(element, "reference_only") {
		t.Fatalf("unexpected declaration span:\n%s", element)
	}
	lookup := func(name string) string { return run(t, registry, "find_symbol", map[string]any{"name": name}) }
	if !strings.Contains(lookup(`"old:item"`), path) ||
		strings.Contains(lookup("reference_only"), path+":reference_only") ||
		strings.Contains(lookup("bad_vendor"), path+":bad_vendor") {
		t.Fatalf("lookup confused a declaration, reference or malformed owner")
	}
	abs := filepath.Join(root, filepath.FromSlash(path))
	stamp, err := os.Stat(abs)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, []byte(strings.Replace(source, "old:item", "new:item", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(abs, stamp.ModTime(), stamp.ModTime()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(lookup(`"new:item"`), path) || strings.Contains(lookup(`"old:item"`), path+":"+key) {
		t.Fatal("same-size edit left stale SQL declarations")
	}
}

func TestSQLBareCRInLineCommentThroughCodeDOMRegistry(t *testing.T) {
	const path = "migrations/schema.sql"
	const source = "-- audit comment\rCREATE TABLE phantom (id INTEGER);\r\n" +
		"CREATE TABLE visible (id INTEGER);"
	registry, _ := structWorkspace(t, map[string]string{path: source})
	listing := run(t, registry, "get_elements", map[string]any{"path": path})
	if strings.Contains(listing, "phantom") || !strings.Contains(listing, "visible") {
		t.Fatalf("get_elements crossed a SQLite line comment:\n%s", listing)
	}
	element := run(t, registry, "get_element", map[string]any{"ref": path + ":visible"})
	if !strings.Contains(element, "3  CREATE TABLE visible (id INTEGER);") {
		t.Fatalf("get_element lost the normalized display line:\n%s", element)
	}
	found := run(t, registry, "find_symbol", map[string]any{"name": "phantom"})
	if strings.Contains(found, path+":phantom") {
		t.Fatalf("find_symbol indexed a declaration inside a SQLite line comment:\n%s", found)
	}
	found = run(t, registry, "find_symbol", map[string]any{"name": "visible"})
	if !strings.Contains(found, path+":visible") {
		t.Fatalf("find_symbol missed an active declaration:\n%s", found)
	}
}
