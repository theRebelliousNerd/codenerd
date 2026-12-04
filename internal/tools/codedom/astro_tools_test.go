package codedom_test

import (
	"strings"
	"testing"

	"codenerd/internal/tools"

	"github.com/stretchr/testify/require"
)

func TestAstroThroughRegisteredReaders(t *testing.T) {
	const path = "web/Panel.astro"
	const unsupported = "web/Title.astro"
	const source = "---\r\nconst shown = true;\r\n---\r\n" +
		"<main>{shown && <p>One</p>}<p>Two</p></main>"
	reg, root := structWorkspace(t, map[string]string{
		path: source, unsupported: "<title><p>text</p></title><aside>after</aside>",
	})
	outline := run(t, reg, "get_elements", map[string]any{"path": path})
	for _, key := range []string{"frontmatter", "element.main", "element.p#1", "element.p#2"} {
		require.Contains(t, outline, path+":"+key)
	}
	const ref = path + ":element.p#2"
	matches := run(t, reg, "find_symbol", map[string]any{"name": "element.p"})
	require.Contains(t, matches, path+":element.p#1")
	require.Contains(t, matches, ref)
	got := run(t, reg, "get_element", map[string]any{"ref": ref})
	_, body, _ := strings.Cut(got, "\n")
	require.Equal(t, "4  <p>Two</p>\n", body)
	require.ErrorContains(t, runErr(reg, "get_element", map[string]any{
		"path": path, "ref": "element.p",
	}), "names 2 elements")
	require.ErrorContains(t, runErr(reg, "replace_element", map[string]any{
		"path": path, "ref": "element.p#2", "source": "<p>changed</p>",
	}), "structural edits are unavailable for astro")
	require.Equal(t, source, readRel(t, root, path))

	blocked := run(t, reg, "get_elements", map[string]any{"path": unsupported})
	require.Contains(t, blocked, "source structure withheld")
	require.Contains(t, blocked, "markup-in-raw-text")
	require.NotContains(t, blocked, tools.StructuralNoRows)
	require.NotContains(t, blocked, unsupported+":element.")
	for _, result := range []string{
		run(t, reg, "find_symbol", map[string]any{"path": unsupported, "name": "aside"}),
		run(t, reg, "package_outline", map[string]any{"path": unsupported}),
	} {
		require.Contains(t, result, "incomplete observation")
		require.Contains(t, result, "Astro source structure withheld")
		require.NotContains(t, result, unsupported+":element.aside")
	}
	require.ErrorContains(t, runErr(reg, "get_element", map[string]any{
		"ref": unsupported + ":element.aside",
	}), "source structure withheld")
}
