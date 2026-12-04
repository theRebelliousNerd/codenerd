package codedom_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSvelteThroughRegisteredReaders(t *testing.T) {
	const path = "web/Panel.svelte"
	const source = "<script>let active = true;</script>\r\n<section>{#if active}" +
		"<Widget/><p>One</p><p>Two</p>{/if}</section>\r\n<style>p {color: blue}</style>"
	reg, root := structWorkspace(t, map[string]string{path: source})
	outline := run(t, reg, "get_elements", map[string]any{"path": path})
	for _, key := range []string{"script", "element.Widget", "element.p#1", "element.p#2", "style"} {
		require.Contains(t, outline, path+":"+key)
	}
	const ref = path + ":element.p#2"
	require.Contains(t, run(t, reg, "find_symbol", map[string]any{"name": ref}), ref)
	matches := run(t, reg, "find_symbol", map[string]any{"name": "element.p"})
	require.Contains(t, matches, path+":element.p#1")
	require.Contains(t, matches, ref)
	got := run(t, reg, "get_element", map[string]any{"ref": ref})
	_, body, _ := strings.Cut(got, "\n")
	require.Equal(t, "2  <p>Two</p>\n", body)
	require.ErrorContains(t, runErr(reg, "get_element", map[string]any{
		"path": path, "ref": "element.p",
	}), "names 2 elements")
	require.ErrorContains(t, runErr(reg, "get_element", map[string]any{
		"path": path, "ref": "active",
	}), "has no element")
	require.ErrorContains(t, runErr(reg, "replace_element", map[string]any{
		"path": path, "ref": "element.p#2", "source": "<p>changed</p>",
	}), "structural edits are unavailable for svelte")
	require.Equal(t, source, readRel(t, root, path))
}
