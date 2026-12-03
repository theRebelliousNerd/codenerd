package codedom_test

import (
	"strings"
	"testing"
)

func TestLuaDeclarationsThroughRegisteredReaders(t *testing.T) {
	const path = "scripts/tasks.lua"
	const source = "-- function comment_only() end\n" +
		"local function prepare() return 1 end\n" +
		"function Service.group:read() return self end\n" +
		"if false then function nested_only() end end\n" +
		"Service.assigned_only = function() end\n"
	reg, _ := structWorkspace(t, map[string]string{path: strings.ReplaceAll(source, "\n", "\r\n")})
	outline := run(t, reg, "get_elements", map[string]any{"path": path})
	for _, ref := range []string{path + ":prepare", path + ":Service.group:read"} {
		if !strings.Contains(outline, ref) {
			t.Fatalf("missing %s in outline:\n%s", ref, outline)
		}
	}
	for _, name := range []string{"comment_only", "nested_only", "assigned_only"} {
		if strings.Contains(outline, name) || strings.Contains(run(t, reg, "find_symbol", map[string]any{"name": name}), path+":") {
			t.Fatalf("unwritten top-level declaration %s", name)
		}
	}
	const ref = path + ":Service.group:read"
	if out := run(t, reg, "find_symbol", map[string]any{"name": ref}); !strings.Contains(out, ref) {
		t.Fatalf("qualified Lua ref not searchable: %s", out)
	}
	out := run(t, reg, "get_element", map[string]any{"ref": ref})
	header, body, ok := strings.Cut(out, "\n")
	if !ok || !strings.Contains(header, path+":3-3  rev ") || body != "3  function Service.group:read() return self end\n" {
		t.Fatalf("incorrect Lua method source by ref: %s", out)
	}
	if got := run(t, reg, "callees_of", map[string]any{"symbol": ref}); !strings.Contains(got, "call resolution is unavailable for this language") {
		t.Fatalf("missing explicit Lua call coverage limit: %s", got)
	}
}
