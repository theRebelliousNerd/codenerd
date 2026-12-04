package codedom_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"codenerd/internal/tools"
	"codenerd/internal/world"
)

func TestJavaMethodBodyThroughRegisteredTools(t *testing.T) {
	const path = "Demo.java"
	const originalBody = "{ return s.length(); }"
	const newBody = "{\r\n        return s.length() * 2; // café\n    }"
	const source = "abstract class Demo {\r\n    Demo() {}\n    abstract int pending();\r\n" +
		"    static int value(int n) { return n + 1; }\n" +
		"    static int value(String s) /* präfix */ " + originalBody + " // suffix\r\n" +
		"    public static void main(String[] args) { System.out.println(value(4) + \":\" + value(\"abc\")); }\n}\r\n"
	reg, root := structWorkspace(t, map[string]string{path: source})
	if desc := reg.Get("get_elements").Description; !strings.Contains(desc, "Java supports revision-bound method body replacement with replace_element body_only=true") {
		t.Fatalf("Java body replacement missing from registered discovery: %s", desc)
	}
	if tool := reg.Get("replace_element"); tool.Schema.Properties["dry_run"].Type != "boolean" ||
		tool.Schema.Properties["body_only"].Type != "boolean" || !strings.Contains(tool.Description, "dry_run=true to preview") {
		t.Fatalf("unexpected registered replacement schema: %+v", tool.Schema)
	}
	var edits []tools.EditedElement
	reg.SetFactSink(func(_ context.Context, record tools.ExecutionRecord) { edits = record.Edits })
	abs := filepath.Join(root, path)
	read := func() string {
		t.Helper()
		b, err := os.ReadFile(abs)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	javaOracle(t, abs, "5:3")
	index := world.NewStructureIndex(root)
	probe := func() map[string]world.StructSymbol {
		t.Helper()
		symbols, _, err := index.FindSymbol(t.Context(), world.SymbolFilter{Path: path, Pattern: "value"})
		if err != nil {
			t.Fatal(err)
		}
		byKey := make(map[string]world.StructSymbol)
		for _, symbol := range symbols {
			byKey[symbol.Key] = symbol
		}
		if len(byKey) != 2 {
			t.Fatalf("expected two value overloads, got %+v", symbols)
		}
		return byKey
	}
	before := probe()
	ref := path + ":Demo.value#2"
	revision := func(ref string) string {
		t.Helper()
		got := run(t, reg, "get_element", map[string]any{"path": path, "ref": ref})
		match := regexp.MustCompile(`rev ([0-9a-f]{12})`).FindStringSubmatch(got)
		if len(match) != 2 {
			t.Fatalf("missing revision from %q", got)
		}
		return match[1]
	}
	rev := revision(ref)
	args := map[string]any{"path": path, "ref": ref, "revision": rev, "source": newBody, "body_only": true, "dry_run": true}
	preview := run(t, reg, "replace_element", args)
	if !strings.Contains(preview, "preview") || !strings.Contains(preview, "s.length() * 2") || read() != source || len(edits) != 0 {
		t.Fatalf("incorrect preview or side effect: %q, edits %+v", preview, edits)
	}
	delete(args, "dry_run")
	bad := func(key, value, fragment string) {
		t.Helper()
		saved := args[key]
		args[key] = value
		_, err := reg.Execute(t.Context(), "replace_element", args)
		if saved == nil {
			delete(args, key)
		} else {
			args[key] = saved
		}
		if err == nil || !strings.Contains(err.Error(), fragment) || read() != source {
			t.Fatalf("%s=%q: error %v, expected %q and unchanged file", key, value, err, fragment)
		}
	}
	bad("dry_run", "true", "dry_run expected boolean")
	bad("body_only", "true", "body_only expected boolean")
	bad("revision", "None", "requires revision")
	bad("ref", "value", "names 2 elements")
	bad("ref", "pending", "requires the exact method ref")
	bad("source", `{ return "\u0061".length(); }`, "Unicode escape sequences")
	bad("source", "{ return ; + }", "syntax")
	bad("source", "static int value(String s) { return 9; }", "brace-delimited")
	bad("source", "{ return 9; } static int other() { return 0; }", "exactly")
	for _, key := range []string{"Demo.Demo", "Demo.pending"} {
		saved := args["revision"]
		args["revision"] = revision(path + ":" + key)
		bad("ref", path+":"+key, "existing Java method with a body")
		args["revision"] = saved
	}

	result := run(t, reg, "replace_element", args)
	if len(edits) != 1 || edits[0].File != path || edits[0].Key != "Demo.value#2" || edits[0].Removed {
		t.Fatalf("unexpected committed edit record: %+v", edits)
	}
	if want := strings.Replace(source, originalBody, newBody, 1); read() != want {
		t.Fatalf("commit changed bytes outside the body, got %q, want %q", read(), want)
	}
	after := probe()
	first, second := "Demo.value#1", "Demo.value#2"
	if !reflect.DeepEqual(before[first], after[first]) || before[second].ID != after[second].ID ||
		before[second].Ref != after[second].Ref || before[second].Signature != after[second].Signature ||
		before[second].Revision == after[second].Revision || before[second].Fingerprint == after[second].Fingerprint ||
		!strings.Contains(result, after[second].Revision) {
		t.Fatalf("unexpected world refresh: before %+v, after %+v, edit %q", before, after, result)
	}
	_, err := reg.Execute(t.Context(), "replace_element", args)
	if err == nil || !strings.Contains(err.Error(), "precondition failed") {
		t.Fatalf("stale idempotent edit accepted: %v", err)
	}
	javaOracle(t, abs, "5:6")
}

func javaOracle(t *testing.T, path, want string) {
	t.Helper()
	if os.Getenv("CODENERD_JAVA_ORACLE") != "1" {
		return
	}
	outDir := t.TempDir()
	cmd := exec.CommandContext(t.Context(), "java", "-m", "jdk.compiler/com.sun.tools.javac.Main", "-d", outDir, path)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("javac: %v\n%s", err, out)
	}
	cmd = exec.CommandContext(t.Context(), "java", "-cp", outDir, "Demo")
	out, err := cmd.CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != want {
		t.Fatalf("java: got %q, %v, want %s", out, err, want)
	}
	t.Logf("javac accepted fixture; java printed %s", strings.TrimSpace(string(out)))
}
