package world

import (
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRegisteredParserRelativeLabelRequiresExistingWorkspaceFile(t *testing.T) {
	root := physicalFixturePath(t, t.TempDir())
	const source = "class Widget:\n    pass\n"
	target := writeWorkspaceFile(t, root, "app/widget.py", source)
	factory := DefaultParserFactory(root)
	assertLabel := func(t *testing.T, input, expected string) {
		t.Helper()
		require.Equal(t, expected, factory.RelativePath(input))
		elements, err := factory.Parse(input, []byte(source))
		require.NoError(t, err)
		require.Len(t, elements, 1)
		require.Equal(t, "py:"+expected+":Widget", elements[0].Ref)
		require.Equal(t, input, elements[0].File)
	}
	for _, input := range []string{"app/widget.py", "./app/widget.py"} {
		t.Run(input, func(t *testing.T) {
			assertLabel(t, filepath.FromSlash(input), input)
		})
	}
	for _, input := range []string{"app/virtual.py", "./app/virtual.py", "../app/widget.py"} {
		t.Run(input, func(t *testing.T) {
			path := filepath.FromSlash(input)
			assertLabel(t, path, path)
		})
	}
	t.Run("distinct_existing_links", func(t *testing.T) {
		for _, link := range []string{"app/first.py", "app/second.py"} {
			makeRegisteredScopeAlias(t, target, filepath.Join(root, filepath.FromSlash(link)))
			assertLabel(t, filepath.FromSlash(link), link)
		}
	})
	if runtime.GOOS == "windows" {
		// Synthetic volumes exercise lexical fallback without accessing an
		// external volume or network share.
		paths := scopePathIdentity{projectRoot: `C:\workspace`}
		for _, path := range []string{`D:relative\virtual.py`, `\rooted\virtual.py`, `\\server\share\virtual.py`} {
			require.Equal(t, path, paths.relativePath(path))
		}
	}
}
