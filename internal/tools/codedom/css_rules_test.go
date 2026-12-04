package codedom_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCSSRulesThroughRegisteredReaders(t *testing.T) {
	const path = "src/ui.v2/card.module.css"
	const ordinary = "src/ui.v2/page.css"
	const source = "/* .ghost { color: blue; } */\r\n" +
		".card { color: red; }\r\n" +
		".card { color: tan; }\r\n" +
		"@media screen {\r\n" +
		"  .card { & > .icon { color: red; } }\r\n" +
		"}\r\n" +
		"@media screen {\r\n" +
		"  .card { color: gold; }\r\n" +
		"}\r\n" +
		":global(.outside) { composes: other from \"./theme.css\"; }\r\n"
	reg, root := structWorkspace(t, map[string]string{path: source, ordinary: "@keyframes slide { from { opacity: 0; } to { opacity: 1; } }\n"})
	found := run(t, reg, "find_symbol", map[string]any{"name": ".card", "path": "src/ui.v2"})
	outline := run(t, reg, "get_elements", map[string]any{"path": path})
	for _, key := range []string{".card#1", ".card#2", "%40media+screen#1/.card", "%40media+screen#2/.card"} {
		for _, got := range []string{outline, found} {
			if !strings.Contains(got, path+":rule/"+key) {
				t.Fatalf("missing scoped key %s in %s", key, got)
			}
		}
	}
	for _, key := range []string{"%40media+screen#1/.card/%26+%3E+.icon", "%3Aglobal%28.outside%29"} {
		if !strings.Contains(outline, path+":rule/"+key) {
			t.Fatalf("missing %s in outline %s", key, outline)
		}
	}
	if strings.Contains(outline, ".ghost") {
		t.Fatalf("comment created a rule: %s", outline)
	}
	const ref = path + ":rule/%40media+screen#1/.card/%26+%3E+.icon"
	got := run(t, reg, "get_element", map[string]any{"ref": ref})
	header, body, ok := strings.Cut(got, "\n")
	if !ok || !strings.Contains(header, path+":5-5  rev ") || body != "5  & > .icon { color: red; }\n" {
		t.Fatalf("nested rule source range included its parent: %q", got)
	}
	got = run(t, reg, "get_elements", map[string]any{"path": ordinary})
	if !strings.Contains(got, ordinary+":rule/%40keyframes+slide/from") || !strings.Contains(got, ordinary+":rule/%40keyframes+slide/to") {
		t.Fatalf("missing written keyframes: %s", got)
	}

	updated := strings.ReplaceAll(source, ".card", ".wide")
	if err := os.WriteFile(filepath.Join(root, path), []byte(updated), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := run(t, reg, "find_symbol", map[string]any{"name": ".card", "path": "src/ui.v2"}); strings.Contains(got, path+":") {
		t.Fatalf("same-size CSS rewrite left stale rules: %s", got)
	}
	if got := run(t, reg, "find_symbol", map[string]any{"name": ".wide", "path": "src/ui.v2"}); !strings.Contains(got, path+":rule/.wide#1") {
		t.Fatalf("same-size CSS rewrite omitted updated rules: %s", got)
	}
	if err := os.Remove(filepath.Join(root, path)); err != nil {
		t.Fatal(err)
	}
	if got := run(t, reg, "find_symbol", map[string]any{"name": ".wide", "path": "src/ui.v2"}); strings.Contains(got, path+":") {
		t.Fatalf("removed CSS retained rules: %s", got)
	}
}

func TestCSSMalformedRuleKeepsCompleteSiblings(t *testing.T) {
	const path = "src/page.css"
	reg, _ := structWorkspace(t, map[string]string{path: "header { color: red; }\n.broken { color: }\nfooter { color: blue; }\n"})
	outline := run(t, reg, "get_elements", map[string]any{"path": path})
	for _, want := range []string{path + ":rule/header", path + ":rule/footer", "syntax_error"} {
		if !strings.Contains(outline, want) {
			t.Fatalf("missing %s in CSS outline: %s", want, outline)
		}
	}
	if strings.Contains(outline, path+":rule/.broken") {
		t.Fatalf("malformed CSS was represented as a complete rule: %s", outline)
	}
	got := run(t, reg, "get_element", map[string]any{"ref": path + ":rule/header"})
	if !strings.Contains(got, "header { color: red; }") || strings.Contains(got, "footer") {
		t.Fatalf("header selector collided with a file address: %s", got)
	}
}
