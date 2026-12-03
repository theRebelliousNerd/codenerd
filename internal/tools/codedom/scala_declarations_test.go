package codedom_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestScalaDeclarationsThroughRegisteredReaders(t *testing.T) {
	const path = "src/Reader.scala"
	const source = "package demo\n" +
		"trait Reader { def read(): Int }\n" +
		"class Service { def read(): Int = 1 }\n" +
		"object Service:\n" +
		"  def read(): Int = 2\n" +
		"  val snippet = \"def stringOnly = 1\" // def commentOnly = 1\n" +
		"def top(): Int = Service.read()\n"
	crlf := strings.ReplaceAll(source, "\n", "\r\n")
	reg, root := structWorkspace(t, map[string]string{path: crlf})
	outline := run(t, reg, "get_elements", map[string]any{"path": path})
	for _, ref := range []string{path + ":demo.Reader.read", path + ":demo.Service.read", path + ":demo.Service#object.read", path + ":demo.top"} {
		if !strings.Contains(outline, ref) {
			t.Fatalf("missing %s in outline:\n%s", ref, outline)
		}
	}
	find := func(name string) string {
		out := run(t, reg, "find_symbol", map[string]any{"name": name})
		_, rows, _ := strings.Cut(out, "\n")
		return rows
	}
	const ref = path + ":demo.Service#object.read"
	if out := find(ref); !strings.Contains(out, ref) {
		t.Fatalf("Scala companion method was not searchable: %s", out)
	}
	out := run(t, reg, "get_element", map[string]any{"ref": ref})
	header, body, ok := strings.Cut(out, "\n")
	if !ok || !strings.Contains(header, path+":5-5  rev ") || body != "5  def read(): Int = 2\n" {
		t.Fatalf("incorrect companion method source: %s", out)
	}
	if got := run(t, reg, "callees_of", map[string]any{"symbol": ref}); !strings.Contains(got, "call resolution is unavailable for this language") {
		t.Fatalf("missing Scala call coverage limit: %s", got)
	}

	abs := filepath.Join(root, filepath.FromSlash(path))
	info, err := os.Stat(abs)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, []byte(strings.ReplaceAll(crlf, "read(): Int = 2", "load(): Int = 2")), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(abs, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	const newRef = path + ":demo.Service#object.load"
	if oldRows, newRows := find(ref), find(newRef); strings.Contains(oldRows, ref) || !strings.Contains(newRows, newRef) {
		t.Fatalf("incorrect symbols after same-size Scala rewrite: old=%q new=%q", oldRows, newRows)
	}
	if err := os.Remove(abs); err != nil {
		t.Fatal(err)
	}
	if rows := find(newRef); strings.Contains(rows, newRef) {
		t.Fatalf("removed Scala source left symbols: %s", rows)
	}
}
