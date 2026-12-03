package codedom_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRDeclarationsThroughRegisteredReaders(t *testing.T) {
	const path = "src/Tasks.R"
	const partial = "before <- function(x) x\nbroken <- function(x) x + * 4\nafter <- function(x) x\n"
	const source = "prepare <- function(x) { x }\n(function(x) x + 1) -> calculate\n"
	reg, root := structWorkspace(t, map[string]string{path: source, "src/partial.r": partial})

	outline := run(t, reg, "get_elements", map[string]any{"path": path})
	const right = path + ":calculate"
	for _, ref := range []string{path + ":prepare", right} {
		if !strings.Contains(outline, ref) {
			t.Fatalf("missing %s in outline:\n%s", ref, outline)
		}
	}
	found := run(t, reg, "find_symbol", map[string]any{"name": right})
	if !strings.Contains(found, right) {
		t.Fatalf("right-assignment target missing from source index: %s", found)
	}
	got := run(t, reg, "get_element", map[string]any{"ref": right})
	header, body, ok := strings.Cut(got, "\n")
	if !ok || !strings.Contains(header, path+":2-2  rev ") || body != "2  (function(x) x + 1) -> calculate\n" {
		t.Fatalf("unexpected right-assignment range and source: %s", got)
	}
	calls := run(t, reg, "callees_of", map[string]any{"symbol": right})
	if !strings.Contains(calls, "call resolution is unavailable for this language") {
		t.Fatalf("expected explicit declaration-only call coverage: %s", calls)
	}

	outline = run(t, reg, "get_elements", map[string]any{"path": "src/partial.r"})
	for _, fragment := range []string{"src/partial.r:before", "src/partial.r:after", "syntax_error"} {
		if !strings.Contains(outline, fragment) {
			t.Fatalf("partial outline missing %s: %s", fragment, outline)
		}
	}
	if strings.Contains(outline, "src/partial.r:broken") {
		t.Fatalf("syntax error was published as a declaration: %s", outline)
	}

	absolute := filepath.Join(root, filepath.FromSlash(path))
	info, err := os.Stat(absolute)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(absolute, []byte(strings.Replace(source, "calculate", "estimator", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(absolute, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	const updated = path + ":estimator"
	oldRows := run(t, reg, "find_symbol", map[string]any{"name": right})
	newRows := run(t, reg, "find_symbol", map[string]any{"name": updated})
	if _, rows, _ := strings.Cut(oldRows, "\n"); strings.Contains(rows, right) || !strings.Contains(newRows, updated) {
		t.Fatalf("same-size update did not retire the old reference: old=%s new=%s", oldRows, newRows)
	}
}
