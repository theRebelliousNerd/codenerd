package codedom_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Exercise the same registry and structure provider that serve model tool calls.
func TestCompiledLanguageDeclarationsFollowSourceThroughTools(t *testing.T) {
	cases := []struct{ path, name, source string }{
		{"src/demo.c", "OldCName", "// int PhantomName(void);\nint OldCName(void) { return 17; }\n"},
		{"src/demo.cpp", "OldCppName", "// class PhantomName {};\nclass OldCppName { public: int value() { return 17; } };\n"},
		{"src/Demo.cs", "OldSharpName", "// class PhantomName {}\nclass OldSharpName { public int Value() { return 17; } }\n"},
		{"src/Demo.java", "OldJavaName", "// class PhantomName {}\nclass OldJavaName { int value() { return 17; } }\n"},
		{"src/demo.rs", "OldRustName", "// fn PhantomName() {}\nfn OldRustName() -> usize { 17 }\n"},
	}
	files := make(map[string]string)
	for _, tc := range cases {
		files[tc.path] = tc.source
	}
	reg, root := structWorkspace(t, files)
	for _, tc := range cases {
		t.Run(tc.path, func(t *testing.T) {
			listing := run(t, reg, "get_elements", map[string]any{"path": tc.path})
			if !strings.Contains(listing, tc.name) || !strings.Contains(listing, "rev ") || strings.Contains(listing, "no parser") {
				t.Fatalf("missing parsed declaration: %s", listing)
			}
			element := run(t, reg, "get_element", map[string]any{"ref": tc.path + ":" + tc.name})
			if !strings.Contains(element, tc.name) || !strings.Contains(element, "17") {
				t.Fatalf("unexpected source: %s", element)
			}
			lookup := func(name string) string { return run(t, reg, "find_symbol", map[string]any{"name": name}) }
			if hits := lookup(tc.name); !strings.Contains(hits, tc.path) {
				t.Fatalf("symbol absent: %s", hits)
			}
			if hits := lookup("PhantomName"); strings.Contains(hits, tc.path) {
				t.Fatalf("comment became a symbol: %s", hits)
			}
			path := filepath.Join(root, filepath.FromSlash(tc.path))
			before, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			newName := strings.Replace(tc.name, "Old", "New", 1)
			if err = os.WriteFile(path, []byte(strings.Replace(tc.source, tc.name, newName, 1)), 0644); err != nil {
				t.Fatal(err)
			}
			if err = os.Chtimes(path, before.ModTime(), before.ModTime()); err != nil {
				t.Fatal(err)
			}
			if hits := lookup(newName); !strings.Contains(hits, tc.path) {
				t.Fatalf("new declaration absent: %s", hits)
			}
			if hits := lookup(tc.name); strings.Contains(hits, tc.path) {
				t.Fatalf("stale declaration: %s", hits)
			}
			if err = os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if hits := lookup(newName); strings.Contains(hits, tc.path) {
				t.Fatalf("deleted declaration: %s", hits)
			}
		})
	}
}
