package world

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestWindowsJunctionScopePreservesDeclarationIdentity(t *testing.T) {
	const source = "prepare() { :; }\n"
	const relative = "scripts/tasks.bash"
	const ref = relative + ":prepare"
	real := physicalFixturePath(t, t.TempDir())
	physical := writeWorkspaceFile(t, real, relative, source)
	outside := writeWorkspaceFile(t, physicalFixturePath(t, t.TempDir()), "outside.bash", source)
	junction := filepath.Join(t.TempDir(), "workspace")
	cmd := exec.CommandContext(t.Context(), "powershell.exe", "-NoProfile", "-NonInteractive", "-Command",
		"$ErrorActionPreference = 'Stop'; New-Item -ItemType Junction -Path $env:CODENERD_SCOPE_JUNCTION -Target $env:CODENERD_SCOPE_LITERAL | Out-Null")
	cmd.Env = append(os.Environ(), "CODENERD_SCOPE_JUNCTION="+junction, "CODENERD_SCOPE_LITERAL="+real)
	output, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", output)
	t.Cleanup(func() { require.NoError(t, os.Remove(junction)) })

	alias := filepath.Join(junction, filepath.FromSlash(relative))
	realInfo, err := os.Stat(physical)
	require.NoError(t, err)
	aliasInfo, err := os.Stat(alias)
	require.NoError(t, err)
	require.True(t, os.SameFile(realInfo, aliasInfo), "junction must reach the literal file")

	lexicalLink := filepath.Join(real, "linked.bash")
	require.NoError(t, os.Symlink(physical, lexicalLink))
	linkedThroughJunction := filepath.Join(junction, "linked.bash")
	factory := DefaultParserFactory(junction)
	for _, candidate := range []struct {
		name, path, ref string
		virtual         bool
	}{
		{name: "literal", path: physical, ref: ref},
		{name: "junction", path: alias, ref: ref},
		{name: "relative", path: filepath.FromSlash(relative), ref: ref},
		{name: "lexical_file_alias", path: linkedThroughJunction, ref: "linked.bash:prepare"},
		{name: "outside", path: outside, ref: filepath.ToSlash(outside) + ":prepare"},
		{name: "virtual_junction", path: filepath.Join(junction, "virtual.bash"), ref: "virtual.bash:prepare", virtual: true},
		{name: "virtual_literal", path: filepath.Join(real, "virtual.bash"), ref: "virtual.bash:prepare", virtual: true},
	} {
		t.Run(candidate.name, func(t *testing.T) {
			t.Run("parser", func(t *testing.T) {
				elements, err := factory.Parse(candidate.path, []byte(source))
				require.NoError(t, err)
				require.Len(t, elements, 1)
				require.Equal(t, candidate.ref, elements[0].Ref)
				require.Equal(t, candidate.path, elements[0].File)
			})
			if candidate.virtual {
				return
			}
			t.Run("file_scope", func(t *testing.T) {
				if !filepath.IsAbs(candidate.path) {
					t.Chdir(junction)
				}
				opened, err := filepath.Abs(candidate.path)
				require.NoError(t, err)
				scope := NewFileScope(junction)
				t.Cleanup(scope.Close)
				require.NoError(t, scope.Open(candidate.path))
				elements := scope.GetCoreElementsByFile(opened)
				require.Len(t, elements, 1)
				require.Equal(t, candidate.ref, elements[0].Ref)
				require.Equal(t, opened, elements[0].File)
				require.NotNil(t, scope.GetCoreElement(candidate.ref))
			})
		})
	}
}
