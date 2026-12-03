package codedom_test

import (
	"strings"
	"testing"
)

func TestScriptAliasReadersPreserveSource(t *testing.T) {
	sources := map[string]string{
		"types/stubs.pyi":     "def fetch(key: str) -> str: ...\n",
		"types/messages.d.ts": "export interface Message { text: string }\n",
		"src/entry.mts":       "export function launch(id: number) { return id; }\n",
		"src/common.cts":      "function load(id: number) { return id; }\n",
		"src/client.mjs":      "export function render() { return 5; }\n",
		"src/server.cjs":      "function dispatch() { return 5; }\n",
	}
	reg, _ := structWorkspace(t, sources)
	for path, name := range map[string]string{
		"types/stubs.pyi": "fetch", "types/messages.d.ts": "Message",
		"src/entry.mts": "launch", "src/common.cts": "load", "src/client.mjs": "render", "src/server.cjs": "dispatch",
	} {
		t.Run(path, func(t *testing.T) {
			outline := run(t, reg, "get_elements", map[string]any{"path": path})
			if !strings.Contains(outline, name) || strings.Contains(outline, "syntax_error") {
				t.Fatalf("unexpected outline: %s", outline)
			}
			ref := path + ":" + name
			read := run(t, reg, "get_element", map[string]any{"ref": ref})
			_, body, ok := strings.Cut(read, "\n")
			if !ok || body != "1  "+sources[path] {
				t.Fatalf("unexpected declaration source: %s", read)
			}
			hits := run(t, reg, "find_symbol", map[string]any{"name": name})
			if !strings.Contains(hits, path+":1-1") || !strings.Contains(hits, "."+name+"  rev ") {
				t.Fatalf("missing %s from find_symbol: %s", ref, hits)
			}
		})
	}
}
