package codedom_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"codenerd/internal/tools"
	"codenerd/internal/world"
)

func TestCSSDeclarationBlockThroughRegisteredTools(t *testing.T) {
	const path = "src/card.module.css"
	const ref = path + ":rule/%40media+all/.card#2"
	const original = "{ color: red; }"
	const replacement = "{\n    color: blue; /* café */\r\n  }"
	const source = "@media all {\r\n  .card { margin: 2px; }\n  .card /* prefix */ " + original +
		" /* suffix */\r\n}\r\n.other { color: green; }\r\n"
	reg, root := structWorkspace(t, map[string]string{path: source})
	abs := filepath.Join(root, filepath.FromSlash(path))
	if err := os.Chmod(abs, 0o640); err != nil {
		t.Fatal(err)
	}
	read := func() string {
		t.Helper()
		b, err := os.ReadFile(abs)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	index := world.NewStructureIndex(root)
	symbols := func() map[string]world.StructSymbol {
		t.Helper()
		found, _, err := index.Outline(t.Context(), path)
		if err != nil {
			t.Fatal(err)
		}
		result := make(map[string]world.StructSymbol)
		for _, sym := range found {
			result[sym.Ref] = sym
		}
		return result
	}
	before := symbols()
	text := run(t, reg, "get_element", map[string]any{"path": path, "ref": ref})
	match := regexp.MustCompile(`rev ([0-9a-f]{12})`).FindStringSubmatch(text)
	if len(match) != 2 {
		t.Fatalf("missing revision: %s", text)
	}
	if desc := reg.Get("get_elements").Description; !strings.Contains(desc, "declaration-only blocks of qualified CSS rules") {
		t.Fatalf("CSS block replacement missing from registered discovery: %s", desc)
	}
	var edits []tools.EditedElement
	reg.SetFactSink(func(_ context.Context, record tools.ExecutionRecord) { edits = record.Edits })
	args := map[string]any{"path": path, "ref": ref, "revision": match[1], "source": replacement, "body_only": true, "dry_run": true}
	deny, gateCalls := true, 0
	reg.SetWriteGuard(func(_ context.Context, name string, guarded map[string]any) error {
		if name != "replace_element" {
			return nil
		}
		gateCalls++
		if guarded["path"] != path || deny {
			return errors.New("fixture write policy denied")
		}
		return nil
	})
	if _, err := reg.Execute(t.Context(), "replace_element", args); err == nil || !strings.Contains(err.Error(), "fixture write policy denied") ||
		gateCalls != 1 || read() != source || len(edits) != 0 {
		t.Fatalf("registered preview bypassed the installed write guard: %v", err)
	}
	deny = false
	preview := run(t, reg, "replace_element", args)
	if !strings.Contains(preview, "preview") || !strings.Contains(preview, "color: blue") || read() != source || len(edits) != 0 {
		t.Fatalf("incorrect preview or side effect: %q, edits %+v", preview, edits)
	}
	delete(args, "dry_run")
	assertRejected := func(arg string, value any, fragment string) {
		t.Helper()
		prior := args[arg]
		args[arg] = value
		_, err := reg.Execute(t.Context(), "replace_element", args)
		args[arg] = prior
		if err == nil || !strings.Contains(err.Error(), fragment) || read() != source {
			t.Fatalf("%s=%q: error %v, expected %q and unchanged file", arg, value, err, fragment)
		}
	}
	assertRejected("ref", ".card", "names 2 elements")
	assertRejected("ref", ".other", "requires the exact CSS rule ref")
	assertRejected("revision", "", "requires revision")
	assertRejected("source", ".card { color: blue; }", "brace-delimited")
	assertRejected("source", "{ color: }", "syntax")
	assertRejected("source", "{ color: blue; } .other { color: yellow; }", "exactly")
	assertRejected("source", "{ .nested { color: blue; } }", "exactly")

	out := run(t, reg, "replace_element", args)
	if want := strings.Replace(source, original, replacement, 1); read() != want {
		t.Fatalf("bytes changed outside block: got %q, want %q", read(), want)
	}
	if len(edits) != 1 || edits[0].File != path || edits[0].Key != before[ref].Key || edits[0].Removed {
		t.Fatalf("unexpected edit record: %+v", edits)
	}
	after := symbols()
	if len(after) != len(before) || after[ref].ID != before[ref].ID || after[ref].Signature != before[ref].Signature ||
		after[ref].Fingerprint == before[ref].Fingerprint || after[ref].Revision == before[ref].Revision ||
		!strings.Contains(out, after[ref].Revision) {
		t.Fatalf("incorrect world metadata after edit: before %+v, after %+v, result %q", before[ref], after[ref], out)
	}
	for _, other := range []string{path + ":rule/%40media+all/.card#1", path + ":rule/.other"} {
		if before[other].Ref == "" || before[other].Fingerprint != after[other].Fingerprint || before[other].Revision != after[other].Revision {
			t.Fatalf("sibling %s changed: %+v -> %+v", other, before[other], after[other])
		}
	}
	if _, err := reg.Execute(t.Context(), "replace_element", args); err == nil || !strings.Contains(err.Error(), "precondition failed") {
		t.Fatalf("stale revision was accepted: %v", err)
	}
	mode, err := os.Stat(abs)
	if err != nil || mode.Mode().Perm() != 0o640 && runtime.GOOS != "windows" {
		t.Fatalf("file permissions changed: %v, %v", mode, err)
	}
}

func TestCSSDeclarationBlockRejectsUnprovenOriginals(t *testing.T) {
	for _, tc := range []struct{ name, source, key, want string }{
		{"malformed sibling", ".card { color: red; }\n.broken { color: }", ".card", "requires a file without syntax errors"},
		{"grouping prelude", "@media all { .card { color: red; } }", "%40media+all", "requires a qualified CSS rule"},
		{"nested rule", ".card { & > .nested { color: red; } }", ".card", "requires a qualified CSS rule"},
		{"keyframes", "@keyframes slide { from { opacity: 0; } }", "%40keyframes+slide/from", "requires a qualified CSS rule"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const path = "card.css"
			reg, root := structWorkspace(t, map[string]string{path: tc.source})
			reg.SetWriteGuard(func(context.Context, string, map[string]any) error { return nil })
			ref := path + ":rule/" + tc.key
			got := run(t, reg, "get_element", map[string]any{"path": path, "ref": ref})
			rev := regexp.MustCompile(`rev ([0-9a-f]{12})`).FindStringSubmatch(got)
			if len(rev) != 2 {
				t.Fatalf("missing original rule revision: %s", got)
			}
			_, err := reg.Execute(t.Context(), "replace_element", map[string]any{
				"path": path, "ref": ref, "revision": rev[1], "source": "{ color: blue; }", "body_only": true,
			})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("edit returned %v; expected %q", err, tc.want)
			}
			if data, err := os.ReadFile(filepath.Join(root, path)); err != nil || string(data) != tc.source {
				t.Fatalf("rejected replacement changed source: %q, %v", data, err)
			}
		})
	}
}
