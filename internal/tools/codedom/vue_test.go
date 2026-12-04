package codedom_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestVueBlocksThroughCodeDOMRegistry(t *testing.T) {
	const path = "components/Card.vue"
	const tmpl = "<template>\r\n  <div>{{ '</template><script>ghost</script>' }}</div>\r\n</template>\r\n"
	const script = "<script setup lang='ts'>\r\nconst nested = 42\r\n</script>\r\n"
	const styles = "<style scoped>p {}</style>\r\n<style scoped src='skin.css' />\r\n"
	registry, root := structWorkspace(t, map[string]string{path: tmpl + script + styles})
	listing := run(t, registry, "get_elements", map[string]any{"path": path})
	for _, expected := range []string{"template", "script_setup", "style_scoped#1", "style_scoped#2", "rev "} {
		require.Contains(t, listing, expected)
	}
	block := run(t, registry, "get_element", map[string]any{"ref": path + ":script_setup"})
	require.Contains(t, block, "<script setup lang='ts'>\n")
	require.Contains(t, block, "const nested = 42\n")
	require.NotContains(t, block, "p {}")
	lookup := func(name string) string {
		return run(t, registry, "find_symbol", map[string]any{"name": name})
	}
	require.Contains(t, lookup("style_scoped"), path+":style_scoped#2")
	require.NotContains(t, lookup("script"), path+":script")
	require.NotContains(t, lookup("nested"), path+":nested")
	file := filepath.Join(root, filepath.FromSlash(path))
	info, err := os.Stat(file)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(file, []byte(tmpl+script+styles[:len(styles)-2]+"<!-- incomplete"), 0o600))
	require.NoError(t, os.Chtimes(file, info.ModTime(), info.ModTime()))
	require.Contains(t, run(t, registry, "get_elements", map[string]any{"path": path}), "partial Vue block evidence")
	require.NoError(t, os.Remove(file))
	require.NotContains(t, lookup("style_scoped"), path+":style_scoped")
}
