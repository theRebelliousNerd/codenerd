package codedom_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestNPMManifestRegisteredReaders(t *testing.T) {
	const path = "packages/web/package.json"
	const source = `{"scripts":{"test":"first","test":"second","private":"neighbor"},"dependencies":{"@scope/pkg":"workspace:*"}}`
	const first = path + ":scripts.test#1"
	const second = path + ":scripts.test#2"
	const dependency = path + ":dependencies.%40scope%2Fpkg"
	reg, _ := structWorkspace(t, map[string]string{
		path:                  source,
		"package-lock.json":   source,
		"other.json":          source,
		"broken/package.json": `{"scripts":{"test":"ok"},}`,
	})
	out := run(t, reg, "get_elements", map[string]any{"path": path, "kind": "npm_script"})
	require.Contains(t, out, first)
	require.Contains(t, out, second)
	require.NotContains(t, out, dependency)
	require.NotContains(t, out, "neighbor")
	out = run(t, reg, "get_element", map[string]any{"ref": second})
	header, body, ok := strings.Cut(out, "\n")
	require.True(t, ok)
	require.Contains(t, header, path+":1-1  rev ")
	require.Equal(t, "1  \"test\":\"second\"\n", body)
	require.Contains(t, run(t, reg, "find_symbol", map[string]any{"name": dependency}), dependency)
	out = run(t, reg, "get_elements", map[string]any{"path": "broken/package.json"})
	require.Contains(t, out, "declarations unavailable")
	require.NotContains(t, out, "scripts.test")
	require.NotContains(t, out, "replace_element")
}
