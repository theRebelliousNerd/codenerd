package codedom_test

import (
	"strings"
	"testing"
)

func TestScopedPackageAndLiteralAtSignRefs(t *testing.T) {
	const dir = "packages/@acme/ui"
	const migrations = "db/tables.sql"
	reg, _ := structWorkspace(t, map[string]string{
		dir + "/one.ts": "export function Card() { return 1 }",
		dir + "/two.ts": "export function Card() { return 2 }",
		migrations:      `CREATE TABLE "sales@retail" (id INTEGER);`,
	})
	find := func(name string) string {
		t.Helper()
		return run(t, reg, "find_symbol", map[string]any{"name": name})
	}
	for _, prefix := range []string{"packages/", migrations + `:"sales`} {
		if result := find(prefix); strings.Contains(result, "  rev ") {
			t.Errorf("truncated ref %q matched a declaration:\n%s", prefix, result)
		}
		if err := runErr(reg, "get_element", map[string]any{"ref": prefix}); err == nil {
			t.Errorf("truncated ref %q resolved", prefix)
		}
	}
	both := find(dir + ".Card")
	for _, file := range []string{"one.ts", "two.ts"} {
		ref := dir + ".Card@" + file
		if !strings.Contains(both, "  "+ref+"  rev ") {
			t.Errorf("undiscriminated lookup missing %s:\n%s", ref, both)
		}
		if result := run(t, reg, "get_element", map[string]any{"ref": ref}); !strings.Contains(result, "function Card()") {
			t.Errorf("exact lookup %s: %s", ref, result)
		}
	}
	const quoted = migrations + `:"sales@retail"`
	if result := find(quoted); !strings.Contains(result, "  "+quoted+"  rev ") {
		t.Errorf("exact SQL ref lost: %s", result)
	}
}
