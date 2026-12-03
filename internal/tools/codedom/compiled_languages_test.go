package codedom_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Exercise the same registry and structure provider that serve model tool calls.
func TestCompiledLanguageDeclarationsFollowSourceThroughTools(t *testing.T) {
	cases := []struct{ path, name, key, source string }{
		{"src/demo.c", "OldCName", "OldCName", "// int PhantomName(void);\nint OldCName(void) { return 17; }\n"},
		{"src/demo.cpp", "OldCppName", "OldCppName", "// class PhantomName {};\nclass OldCppName { public: int value() { return 17; } };\n"},
		{"src/Demo.cs", "OldSharpName", "OldSharpName", "// class PhantomName {}\nclass OldSharpName { public int Value() { return 17; } }\n"},
		{"src/Demo.java", "OldJavaName", "OldJavaName", "// class PhantomName {}\nclass OldJavaName { int value() { return 17; } }\n"},
		{"src/demo.rs", "OldRustName", "OldRustName", "// fn PhantomName() {}\nfn OldRustName() -> usize { 17 }\n"},
		{"src/demo.rb", "OldRubyName", "OldRubyName", "# class PhantomName; end\nclass OldRubyName\n  def value = 17\nend\n"},
		{"src/demo.php", "OldPHPName", "App.Lib.OldPHPName", "<?php\nnamespace App\\Lib;\n// class PhantomName {}\nclass OldPHPName { function value() { return 17; } }\n"},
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
			element := run(t, reg, "get_element", map[string]any{"ref": tc.path + ":" + tc.key})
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

func TestCompiledElementReadsExactUTF8Span(t *testing.T) {
	cases := []struct {
		path, key, enclosing, declaration, sibling string
	}{
		{"sample.c", "word", "", `const char *word(void) { return "café"; }`, "int adjacent;"},
		{"sample.cpp", "word", "", `const char *word() { return "café"; }`, "int adjacent;"},
		{"Sample.cs", "Sample.Word", "class Sample", `string Word() { return "café"; }`, "int adjacent;"},
		{"Sample.java", "Sample.word", "class Sample", `String word() { return "café"; }`, "int adjacent;"},
		{"sample.rs", "word", "", `fn word() -> &'static str { "café" }`, "fn adjacent() {}"},
	}

	files := make(map[string]string)
	for _, tc := range cases {
		line := "/* 漢字 */ " + tc.declaration + " " + tc.sibling
		if tc.enclosing != "" {
			line = tc.enclosing + " { " + line + " }"
		}
		files[tc.path] = "// résumé\r\n" + line + "\r\n"
	}
	registry, _ := structWorkspace(t, files)
	for _, tc := range cases {
		t.Run(tc.path, func(t *testing.T) {
			out := run(t, registry, "get_element", map[string]any{"ref": tc.path + ":" + tc.key})
			header, body, ok := strings.Cut(out, "\n")
			if !ok || !strings.Contains(header, tc.path+":2-2  rev ") || body != "2  "+tc.declaration+"\n" {
				t.Fatalf("expected only the exact UTF-8 declaration on line 2, got:\n%s", out)
			}
		})
	}
}

func TestNativeDeclarationFormsThroughRegistry(t *testing.T) {
	cases := []struct{ path, key, name, snippet, source string }{
		{"src/constraint.cpp", "Readable", "Readable", "template<typename T> concept Readable", "template<typename T> concept Readable = requires(T t) { t.read(); };"},
		{"src/convert.cpp", "Device.operator bool#2", "operator bool", "return true;", "struct Device { explicit operator bool() const; }; Device::operator bool() const { return true; }"},
		{"src/Convert.cs", "Demo.Device.operator int", "operator int", "explicit operator int", "namespace Demo; public class Device { public static explicit operator int(Device value) => 7; }"},
		{"src/macros.rs", "emit_value", "emit_value", "macro_rules! emit_value", "macro_rules! emit_value { () => { fn GeneratedOnly() {} }; }"},
	}
	files := make(map[string]string)
	for _, tc := range cases {
		files[tc.path] = tc.source
	}
	reg, _ := structWorkspace(t, files)
	for _, tc := range cases {
		t.Run(tc.path, func(t *testing.T) {
			if listing := run(t, reg, "get_elements", map[string]any{"path": tc.path}); !strings.Contains(listing, tc.name) || !strings.Contains(listing, "rev ") {
				t.Fatalf("declaration absent from listing: %s", listing)
			}
			if source := run(t, reg, "get_element", map[string]any{"ref": tc.path + ":" + tc.key}); !strings.Contains(source, tc.snippet) {
				t.Fatalf("declaration has wrong source: %s", source)
			}
			if hits := run(t, reg, "find_symbol", map[string]any{"name": tc.name}); !strings.Contains(hits, tc.path) {
				t.Fatalf("declaration absent from workspace lookup: %s", hits)
			}
		})
	}
	if hits := run(t, reg, "find_symbol", map[string]any{"name": "GeneratedOnly"}); strings.Contains(hits, "src/macros.rs") {
		t.Fatalf("macro token tree became an actual function: %s", hits)
	}
}

func TestPHPQualifiedReadsAndUnresolvedCallsThroughRegistry(t *testing.T) {
	const path = "app/demo.php"
	const target = `protected function word() { return "café"; }`
	src := "<?php\r\nnamespace Demo\\Api { class Worker { /* 漢字 */ " + target +
		" function sibling() {} } }\r\nnamespace Elsewhere { class Worker { function word() {} } }\r\n"
	reg, _ := structWorkspace(t, map[string]string{path: src})
	ref := path + ":Demo.Api.Worker.word"
	listing := run(t, reg, "get_elements", map[string]any{"path": path})
	for _, key := range []string{ref, path + ":Elsewhere.Worker.word"} {
		if !strings.Contains(listing, key) {
			t.Fatalf("missing %s in %s", key, listing)
		}
	}
	out := run(t, reg, "get_element", map[string]any{"ref": ref})
	header, body, ok := strings.Cut(out, "\n")
	if !ok || !strings.Contains(header, path+":2-2  rev ") || body != "2  "+target+"\n" {
		t.Fatalf("unexpected UTF-8 declaration result:\n%s", out)
	}
	calls := run(t, reg, "callees_of", map[string]any{"symbol": ref})
	if !strings.Contains(calls, "call resolution is unavailable for this language") {
		t.Fatalf("missing PHP call coverage deficit: %s", calls)
	}
}

func TestCPPQualifiedMemberThroughRegisteredReaders(t *testing.T) {
	const path = "src/device.cpp"
	const source = "namespace api {\nclass Device { public: int run(); };\nint Device::run() { return 1; }\n}\n"
	reg, _ := structWorkspace(t, map[string]string{path: source})
	found := run(t, reg, "find_symbol", map[string]any{"name": "run"})
	if !strings.Contains(found, path+":2-2  method  ") || !strings.Contains(found, path+":3-3  method  ") {
		t.Fatalf("declaration and definition must be separate method candidates: %s", found)
	}
	read := run(t, reg, "get_element", map[string]any{"ref": path + ":api.Device.run#2"})
	head, body, ok := strings.Cut(read, "\n")
	if !ok || !strings.Contains(head, path+":3-3  rev ") || body != "3  int Device::run() { return 1; }\n" {
		t.Fatalf("definition range or source changed: %s", read)
	}
}
