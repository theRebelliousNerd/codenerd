package codedom_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestHTMLThroughRegisteredReaders(t *testing.T) {
	const path = "web/page.HTML"
	const second = "web/fragment.htm"
	const source = "<!-- <missing> -->\r\n<MAIN id=panel>\r\n" +
		"  <button id=add>One</button><button id=add>Two</button>\r\n</MAIN>\r\n"
	reg, root := structWorkspace(t, map[string]string{path: source, second: "<input id=query>\n"})
	outline := run(t, reg, "get_elements", map[string]any{"path": path, "kind": "html_element"})
	for _, ref := range []string{"main#panel", "button#add@1", "button#add@2"} {
		require.Contains(t, outline, path+":"+ref)
	}
	require.NotContains(t, outline, ":missing")
	require.Contains(t, run(t, reg, "get_elements", map[string]any{"path": second}), second+":input#query")
	const ref = path + ":button#add@2"
	for _, args := range []map[string]any{{"ref": ref}, {"path": path, "ref": "button#add@2"}} {
		result := run(t, reg, "get_element", args)
		_, body, _ := strings.Cut(result, "\n")
		require.Equal(t, "3  <button id=add>Two</button>\n", body)
	}
	require.Contains(t, run(t, reg, "find_symbol", map[string]any{"name": ref}), ref)
	require.Contains(t, run(t, reg, "find_symbol", map[string]any{"name": path + ":button#add"}), path+":button#add@1")
	for _, args := range []map[string]any{{"ref": path + ":button#add"}, {"path": path, "ref": "button"}} {
		err := runErr(reg, "get_element", args)
		require.ErrorContains(t, err, "names 2 elements")
		require.ErrorContains(t, err, ref)
	}
	require.ErrorContains(t, runErr(reg, "get_element", map[string]any{"path": path, "ref": "missing"}), "has no element")
	require.ErrorContains(t, runErr(reg, "replace_element", map[string]any{
		"path": path, "ref": "button#add@2", "source": "<button>Changed</button>",
	}), "structural edits are unavailable for html")
	require.Equal(t, source, readRel(t, root, path))
}
