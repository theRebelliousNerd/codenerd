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
