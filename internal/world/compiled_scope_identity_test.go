package world

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCompiledScopeParserProjectsPhysicalWorkspaceIdentity(t *testing.T) {
	root := physicalFixturePath(t, t.TempDir())
	const source = "prepare() { :; }\n"
	const path = "scripts/tasks.bash"
	physical := writeWorkspaceFile(t, root, path, source)
	alias := filepath.Join(t.TempDir(), "workspace")
	if err := os.Symlink(root, alias); err != nil {
		t.Skipf("workspace alias unavailable: %v", err)
	}
	outside := physicalFixturePath(t, writeWorkspaceFile(t, t.TempDir(), "elsewhere.bash", source))
	plain := writeWorkspaceFile(t, root, "plain.txt", source)
	insideAlias := filepath.Join(alias, "command.bash")
	require.NoError(t, os.Symlink(plain, insideAlias))
	outsideAlias := filepath.Join(t.TempDir(), "elsewhere.bash")
	require.NoError(t, os.Symlink(outside, outsideAlias))
	factory := DefaultParserFactory(alias)

	for _, candidate := range []struct {
		name, path, ref string
	}{
		{"physical", physical, path + ":prepare"},
		{"alias", filepath.Join(alias, filepath.FromSlash(path)), path + ":prepare"},
		{"relative", filepath.FromSlash(path), path + ":prepare"},
		{"lexical_file_alias", insideAlias, "command.bash:prepare"},
		{"outside", outside, filepath.ToSlash(outside) + ":prepare"},
		{"outside_alias", outsideAlias, filepath.ToSlash(outsideAlias) + ":prepare"},
		{"missing", filepath.Join(alias, "missing.bash"), "missing.bash:prepare"},
	} {
		t.Run(candidate.name, func(t *testing.T) {
			elements, err := factory.Parse(candidate.path, []byte(source))
			require.NoError(t, err)
			require.Len(t, elements, 1)
			require.Equal(t, candidate.ref, elements[0].Ref)
			require.Equal(t, candidate.path, elements[0].File)
		})
	}
}
