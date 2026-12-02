package codedom_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSwiftDeclarationsThroughRegisteredTools(t *testing.T) {
	const path = "Sources/Worker.swift"
	const text = `// func Phantom() {}
public protocol Runner {
    func run(_ value: Int) -> String
}
public struct Worker<T>: Runner {
    public func run(_ value: Int) -> String { "café" }
    public func run(named value: String) -> String { value }
}
extension Worker where T: Equatable {
    func extra() -> Bool { true }
}
extension Worker where T: Hashable {
    func extra() -> Bool { false }
}
`
	reg, root := structWorkspace(t, map[string]string{path: text})
	listing := run(t, reg, "get_elements", map[string]any{"path": path})
	for _, key := range []string{"Runner.run", "Worker.run#1", "Worker.run#2", "extension Worker@"} {
		if !strings.Contains(listing, key) {
			t.Fatalf("missing %q in outline:\n%s", key, listing)
		}
	}
	source := run(t, reg, "get_element", map[string]any{"ref": path + ":Worker.run#1"})
	if !strings.Contains(source, `public func run(_ value: Int) -> String { "café" }`) ||
		!strings.Contains(source, path+":6-6  rev ") || strings.Contains(source, "named value") {
		t.Fatalf("overload span differs: %s", source)
	}
	find := func(name string) string { return run(t, reg, "find_symbol", map[string]any{"name": name}) }
	extensions := find("extra")
	if strings.Count(extensions, ".extra") < 2 || strings.Contains(extensions, "#1") || strings.Contains(extensions, "#2") {
		t.Fatalf("extension declarations lost their written scope: %s", extensions)
	}
	if strings.Contains(find("Phantom"), path) {
		t.Fatal("comment became a symbol")
	}
	abs := filepath.Join(root, filepath.FromSlash(path))
	stat, err := os.Stat(abs)
	if err != nil {
		t.Fatal(err)
	}
	next := strings.ReplaceAll(text, "func extra", "func other")
	if err := os.WriteFile(abs, []byte(next), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(abs, stat.ModTime(), stat.ModTime()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(find("other"), path) || strings.Contains(find("extra"), path) {
		t.Fatal("same-size Swift source edit left stale symbols")
	}
	if err := os.Remove(abs); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(find("other"), path) {
		t.Fatal("removed Swift source left symbols")
	}
}

func TestSwiftTypedThrowsThroughRegisteredTools(t *testing.T) {
	const path = "Sources/Typed.swift"
	const declaration = `public func read() throws(ReadFailure) -> String { "café" }`
	const source = "enum ReadFailure: Error { case unavailable }\n" + declaration + "\n"
	const brokenPath = "Sources/Broken.swift"
	reg, _ := structWorkspace(t, map[string]string{
		path:       strings.ReplaceAll(source, "\n", "\r\n"),
		brokenPath: "func invalid() throws(ReadFailure) { throw }\n",
	})
	listing := run(t, reg, "get_elements", map[string]any{"path": path})
	if !strings.Contains(listing, "throws(ReadFailure)") || !strings.Contains(listing, "rev ") || strings.Contains(listing, "syntax_error") {
		t.Fatalf("typed throws produced an incomplete outline: %s", listing)
	}
	out := run(t, reg, "get_element", map[string]any{"ref": path + ":read"})
	header, body, ok := strings.Cut(out, "\n")
	if !ok || !strings.Contains(header, path+":2-2  rev ") || body != "2  "+declaration+"\n" {
		t.Fatalf("typed throws declaration did not preserve bytes or line: %s", out)
	}
	broken := run(t, reg, "get_elements", map[string]any{"path": brokenPath})
	if !strings.Contains(broken, "syntax_error") {
		t.Fatalf("an unrelated syntax error was concealed: %s", broken)
	}
}
