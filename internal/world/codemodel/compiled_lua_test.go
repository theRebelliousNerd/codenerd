package codemodel

import (
	"strings"
	"testing"
)

func TestLuaDeclarationsPreserveWrittenTopLevelRanges(t *testing.T) {
	const source = "-- function ghost() end\n" +
		"local description = [=[function phantom() end]=]\n" +
		"local function helper(x, ...)\n  local function nested() end\n  return x\nend\n" +
		"function build(x) return x end\n" +
		"function M.sub.read(x) return x end\n" +
		"function M . sub : read() return self end\n" +
		"function repeatable() end; function repeatable() return 2 end\n" +
		"if false then function conditional() end end\n" +
		"M.assigned = function() end\n"
	model, ok := Parse("Fixture.lua", strings.ReplaceAll(source, "\n", "\r\n"))
	if !ok || model == nil || !model.Parsed || model.Source != source {
		t.Fatalf("Lua did not parse to its normalized source: %+v", model)
	}
	cases := []struct {
		key, name, owner string
		kind             Kind
		text             string
	}{
		{"helper", "helper", "", KindFunction, "local function helper(x, ...)\n  local function nested() end\n  return x\nend"},
		{"build", "build", "", KindFunction, "function build(x) return x end"},
		{"M.sub.read", "read", "M.sub", KindFunction, "function M.sub.read(x) return x end"},
		{"M.sub:read", "read", "M.sub", KindMethod, "function M . sub : read() return self end"},
		{"repeatable#1", "repeatable", "", KindFunction, "function repeatable() end"},
		{"repeatable#2", "repeatable", "", KindFunction, "function repeatable() return 2 end"},
	}
	if len(model.Elements) != len(cases) {
		t.Fatalf("got %d elements, want %d: %+v", len(model.Elements), len(cases), model.Elements)
	}
	for _, tc := range cases {
		e := model.Element(tc.key)
		start := strings.Index(source, tc.text)
		line := strings.Count(source[:start], "\n") + 1
		if e == nil || e.Kind != tc.kind || e.Receiver != tc.owner || e.Name != tc.name ||
			e.Start != start || e.End != start+len(tc.text) || e.StartLine != line ||
			model.Text(e) != tc.text || model.Source[e.NameStart:e.NameEnd] != tc.name ||
			e.Revision != Revision(tc.text) || e.Exported {
			t.Errorf("%s lost original name, span, or revision: %+v", tc.key, e)
		}
	}
}

func TestLuaDeclarationsKeepSyntaxDiagnostic(t *testing.T) {
	const source = "local function good() end\nfunction unfinished( end\n"
	model, ok := Parse("Broken.lua", source)
	if !ok || model == nil || model.Parsed || model.Err == nil || len(model.Errors) == 0 {
		t.Fatalf("missing syntax diagnostic: %+v", model)
	}
	if e := model.Element("good"); e == nil || model.Text(e) != "local function good() end" ||
		len(model.Elements) != 2 || model.Elements[1].Kind != KindSyntaxError ||
		model.Element("unfinished") != nil || model.Errors[0].Line != 2 || model.Errors[0].Column != 1 {
		t.Fatalf("bad source yielded wrong ranges or declarations: %+v", model)
	}
}
