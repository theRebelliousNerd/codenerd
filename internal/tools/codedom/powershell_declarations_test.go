package codedom_test

import (
	"strings"
	"testing"
)

func TestPowerShellDeclarationsThroughRegisteredReaders(t *testing.T) {
	const path = "scripts/Tasks.PSM1"
	const source = "# function Ghost-Test {}\r\nfunction Set-Café {}\r\nfilter script:Read-Task {\r\n    $_\r\n}\r\n"
	reg, _ := structWorkspace(t, map[string]string{path: source})
	outline := run(t, reg, "get_elements", map[string]any{"path": path})
	const ref = path + ":script:Read-Task"
	for _, want := range []string{ref, path + ":Set-Café"} {
		if !strings.Contains(outline, want) {
			t.Fatalf("missing %s in declaration listing: %s", want, outline)
		}
	}
	if strings.Contains(outline, "Ghost-Test") {
		t.Fatalf("comment appeared as a declaration: %s", outline)
	}
	if found := run(t, reg, "find_symbol", map[string]any{"name": ref}); !strings.Contains(found, ref) {
		t.Fatalf("scoped declaration missing from source index: %s", found)
	}
	got := run(t, reg, "get_element", map[string]any{"ref": ref})
	header, body, ok := strings.Cut(got, "\n")
	if !ok || !strings.Contains(header, path+":3-5  rev ") || body != "3  filter script:Read-Task {\n4      $_\n5  }\n" {
		t.Fatalf("incorrect scoped filter source by ref: %s", got)
	}
	if got := run(t, reg, "callees_of", map[string]any{"symbol": ref}); !strings.Contains(got, "call resolution is unavailable for this language") {
		t.Fatalf("expected explicit declaration-only call coverage: %s", got)
	}
}
