package codedom_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTypeScriptSignaturesThroughRegisteredTools(t *testing.T) {
	const path = "lib.d.ts"
	const ref = path + ":signature Api.read"
	const original = "export declare namespace Api { export function read(value: string): string; }\n"
	reg, root := structWorkspace(t, map[string]string{
		path:           original,
		"ordinary.tsx": "export function Visible() { return <strong>rendered</strong>; }\n",
		"use.ts":       "import { Api } from './lib';\nexport function use() { return Api.read('x'); }\n",
	})
	list := run(t, reg, "get_elements", map[string]any{"path": path})
	if !strings.Contains(list, ref) || !strings.Contains(list, "function_signature") {
		t.Fatalf("signature missing: %s", list)
	}
	read := run(t, reg, "get_element", map[string]any{"ref": ref})
	if !strings.Contains(read, "export function read(value: string): string;") || strings.Contains(read, "namespace Api {") {
		t.Fatalf("signature is not navigable by its exact span: %s", read)
	}
	callers := run(t, reg, "callers_of", map[string]any{"symbol": ref})
	if !strings.Contains(callers, "declaration-only signatures") || strings.Contains(callers, "use.ts:2") {
		t.Fatalf("signature resolved as a runtime target: %s", callers)
	}
	callees := run(t, reg, "callees_of", map[string]any{"symbol": "./use"})
	if !strings.Contains(callees, "Api.read") || strings.Contains(callees, ref) {
		t.Fatalf("ordinary caller matched a signature as implementation: %s", callees)
	}
	_, err := reg.Execute(t.Context(), "replace_element", map[string]any{
		"path": path, "ref": ref, "source": "export function read(value: string): string;",
	})
	if err == nil || !strings.Contains(err.Error(), "declaration-only signature") {
		t.Fatalf("signature gained structural edit permission: %v", err)
	}
	tsx := run(t, reg, "get_elements", map[string]any{"path": "ordinary.tsx"})
	if !strings.Contains(tsx, "Visible") || !strings.Contains(tsx, "component") {
		t.Fatalf("ordinary TSX component changed: %s", tsx)
	}
	abs := filepath.Join(root, path)
	info, err := os.Stat(abs)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, []byte(strings.ReplaceAll(original, "read", "view")), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(abs, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	old := run(t, reg, "find_symbol", map[string]any{"path": path, "name": "read"})
	fresh := run(t, reg, "find_symbol", map[string]any{"path": path, "name": "view"})
	if strings.Contains(old, ref) || !strings.Contains(fresh, path+":signature Api.view") {
		t.Fatalf("stale signature after edit: old=%s fresh=%s", old, fresh)
	}
}

func TestTypeScriptDeclarationAliasSignaturesThroughRegisteredTools(t *testing.T) {
	reg, _ := structWorkspace(t, map[string]string{
		"first.d.mts":  "export declare function first(value: string): string;\n",
		"second.d.cts": "export declare function second(value: number): number;\n",
		"widget.tsx":   "export declare function paint(): string;\nexport function Widget() { return <main>painted</main>; }\n",
	})
	for path, name := range map[string]string{"first.d.mts": "first", "second.d.cts": "second", "widget.tsx": "paint"} {
		ref := path + ":signature " + name
		got := run(t, reg, "find_symbol", map[string]any{"path": path, "name": name})
		if !strings.Contains(got, ref) || !strings.Contains(got, "function_signature") {
			t.Fatalf("find_symbol missed %s: %s", ref, got)
		}
		got = run(t, reg, "get_element", map[string]any{"ref": ref})
		if !strings.Contains(got, "export declare function "+name) {
			t.Fatalf("get_element missed %s: %s", ref, got)
		}
	}
	got := run(t, reg, "find_symbol", map[string]any{"path": "widget.tsx", "name": "Widget"})
	if !strings.Contains(got, "component") {
		t.Fatalf("ordinary TSX component changed: %s", got)
	}
}
