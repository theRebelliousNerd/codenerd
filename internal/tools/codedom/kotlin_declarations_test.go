package codedom_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestKotlinDeclarationsThroughRegisteredTools(t *testing.T) {
	const path = "src/Worker.kt"
	const source = `package demo.worker

// fun Mirage() {}
interface Runner {
    fun run(value: String): String
}
data class Worker(val title: String, temporary: Int) : Runner {
    override fun run(value: String): String = "café"
    fun run(value: Int): String = value.toString()
    fun hideLocal() {
        fun unseen() {}
    }
}
fun String.label(): String = this
fun Int.label(): String = toString()
`
	reg, root := structWorkspace(t, map[string]string{path: source})
	outline := run(t, reg, "get_elements", map[string]any{"path": path})
	for _, key := range []string{
		"Runner.run", "Worker.run#1", "Worker.run#2", "Worker.title",
		"extension String.label", "extension Int.label",
	} {
		if !strings.Contains(outline, key) {
			t.Fatalf("missing %q from registered outline:\n%s", key, outline)
		}
	}
	for _, wrongName := range []string{"Worker.temporary", "Mirage", "unseen"} {
		if strings.Contains(outline, wrongName) {
			t.Fatalf("non-member %s is in outline:\n%s", wrongName, outline)
		}
	}
	got := run(t, reg, "get_element", map[string]any{"ref": path + ":Worker.run#1"})
	header, body, ok := strings.Cut(got, "\n")
	if !ok || !strings.Contains(header, path+":8-8  rev ") ||
		body != "8  override fun run(value: String): String = \"café\"\n" {
		t.Fatalf("overload source differs:\n%s", got)
	}
	find := func(name string) string { return run(t, reg, "find_symbol", map[string]any{"name": name}) }
	if hits := find("label"); !strings.Contains(hits, "extension String.label") || !strings.Contains(hits, "extension Int.label") {
		t.Fatalf("extension candidates lost their receivers:\n%s", hits)
	}
	abs := filepath.Join(root, filepath.FromSlash(path))
	stat, err := os.Stat(abs)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, []byte(strings.ReplaceAll(source, ".label()", ".title()")), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(abs, stat.ModTime(), stat.ModTime()); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(find("label"), path) || !strings.Contains(find("title"), "extension String.title") {
		t.Fatal("same-size Kotlin rewrite left stale symbols")
	}
	if err := os.Remove(abs); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(find("title"), path) {
		t.Fatal("removed Kotlin source left symbols")
	}
}

func TestKotlinCompactInterfaceThroughRegisteredTools(t *testing.T) {
	const path = "src/Reader.kt"
	const header = "interface Reader { fun read(): List<String> fun count(): Int}"
	const bad = "src/Broken.kt"
	reg, _ := structWorkspace(t, map[string]string{
		path: "package sample\r\n// café\r\n" + header + "\r\n",
		bad:  header + "\nfun syntaxError() =\n",
	})
	outline := run(t, reg, "get_elements", map[string]any{"path": path})
	if strings.Contains(outline, "syntax_error") || !strings.Contains(outline, "Reader.read") || !strings.Contains(outline, "Reader.count") {
		t.Fatalf("the compact member lost its outline: %s", outline)
	}
	out := run(t, reg, "get_element", map[string]any{"ref": path + ":Reader.count"})
	meta, body, ok := strings.Cut(out, "\n")
	if !ok || !strings.Contains(meta, path+":3-3  rev ") || body != "3  fun count(): Int\n" {
		t.Fatalf("the compact member lost its original text or position: %s", out)
	}
	found := run(t, reg, "find_symbol", map[string]any{"name": "count", "path": path})
	if !strings.Contains(found, path+":Reader.count") {
		t.Fatalf("count was missing from the workspace index: %s", found)
	}
	if out := run(t, reg, "get_element", map[string]any{"ref": path + ":Reader.read"}); !strings.HasSuffix(out, "3  fun read(): List<String>\n") {
		t.Fatalf("the generic method lost its original text: %s", out)
	}
	if out := run(t, reg, "get_elements", map[string]any{"path": bad}); !strings.Contains(out, "syntax_error") {
		t.Fatalf("a separate error was lost: %s", out)
	}
}
