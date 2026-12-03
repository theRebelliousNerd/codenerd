package codedom_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBashDeclarationsThroughRegisteredReaders(t *testing.T) {
	const path = "scripts/tasks.bash"
	const first = `prepare() { printf '%s\n' 'café'; }`
	const second = `function describe { :; }`
	src := "#!/usr/bin/env bash\n" + first + "\n" + second + "\n" +
		"outer() { inner() { :; }; }\n" +
		"if true; then conditional() { :; }; fi\n" +
		"cat <<'HERE'\nphantom() { :; }\nHERE\n"
	reg, root := structWorkspace(t, map[string]string{
		path:                strings.ReplaceAll(src, "\n", "\r\n"),
		"scripts/legacy.sh": "legacy() { :; }\n",
	})
	outline := run(t, reg, "get_elements", map[string]any{"path": path})
	for _, name := range []string{"prepare", "describe", "outer"} {
		if !strings.Contains(outline, path+":"+name) {
			t.Fatalf("missing %s in outline:\n%s", name, outline)
		}
	}
	find := func(name string) string {
		return run(t, reg, "find_symbol", map[string]any{"name": name})
	}
	for _, name := range []string{"inner", "conditional", "phantom", "legacy"} {
		if result := find(name); strings.Contains(result, path+":") || strings.Contains(result, "scripts/legacy.sh:") {
			t.Fatalf("unexpected static Bash symbol for %q: %s", name, result)
		}
	}
	for _, def := range []struct {
		name, text, line string
	}{{"prepare", first, "2"}, {"describe", second, "3"}} {
		ref := path + ":" + def.name
		out := run(t, reg, "get_element", map[string]any{"ref": ref})
		header, body, ok := strings.Cut(out, "\n")
		if !ok || !strings.Contains(header, path+":"+def.line+"-"+def.line+"  rev ") || body != def.line+"  "+def.text+"\n" {
			t.Fatalf("incorrect Bash declaration span: %s", out)
		}
	}
	calls := run(t, reg, "callees_of", map[string]any{"symbol": path + ":prepare"})
	if !strings.Contains(calls, "call resolution is unavailable for this language") {
		t.Fatalf("missing Bash call coverage deficit: %s", calls)
	}
	abs := filepath.Join(root, filepath.FromSlash(path))
	stat, err := os.Stat(abs)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, []byte(strings.ReplaceAll(strings.Replace(src, "prepare", "collect", 1), "\n", "\r\n")), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(abs, stat.ModTime(), stat.ModTime()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(find("collect"), path+":") || strings.Contains(find("prepare"), path+":") {
		t.Fatal("same-size Bash edit left stale structure")
	}
	if err := os.Remove(abs); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(find("collect"), path+":") {
		t.Fatal("removed Bash file left structure")
	}
}
