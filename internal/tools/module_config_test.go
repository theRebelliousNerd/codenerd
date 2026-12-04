package tools

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"codenerd/internal/config"
	"codenerd/internal/workspace"
	"codenerd/internal/world/codemodel"

	"github.com/stretchr/testify/require"
)

func TestCodeDOMModuleConfigReaderEnforcesWorkspaceAndReadLimits(t *testing.T) {
	root := t.TempDir()
	write := func(path string, content []byte) string {
		t.Helper()
		path = filepath.Join(root, path)
		require.NoError(t, os.WriteFile(path, content, 0o600))
		return path
	}
	data := []byte(`{"type":"module"}`)
	pkg := write("package.json", data)
	secret := write("secret-package.json", data)
	big := write("big-package.json", bytes.Repeat([]byte(" "), codemodel.MaxModuleConfigBytes+1))
	outside := filepath.Join(t.TempDir(), "outside.json")
	require.NoError(t, os.WriteFile(outside, data, 0o600))
	SetSecretPathPatterns(append(config.DefaultSecretPaths(), "secret-package.json"))
	t.Cleanup(func() { SetSecretPathPatterns(config.DefaultSecretPaths()) })
	mem, err := workspace.For(root)
	require.NoError(t, err)
	require.NoError(t, mem.Refresh())
	reader := CodeDOMModuleConfigReader(t.Context(), root, mem)

	content, err := reader(pkg)
	require.NoError(t, err)
	require.Equal(t, data, content)
	for _, denied := range []string{secret, big} {
		_, err := reader(denied)
		require.ErrorIs(t, err, fs.ErrPermission)
	}
	_, err = reader(outside)
	require.ErrorIs(t, err, ErrPathOutsideWorkspace)
	for name, target := range map[string]string{"outside-link.json": outside, "secret-link.json": secret} {
		alias := filepath.Join(root, name)
		if err := os.Symlink(target, alias); err != nil {
			continue
		}
		_, err := reader(alias)
		require.Error(t, err)
	}
}
