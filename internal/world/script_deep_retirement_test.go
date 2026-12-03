package world

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"codenerd/internal/core"
	"codenerd/internal/store"
	"codenerd/internal/types"
	"codenerd/internal/world/codemodel"

	"github.com/stretchr/testify/require"
)

func TestScriptFastRefreshRetiresOldDeepDeclarations(t *testing.T) {
	for _, fixture := range []struct {
		path, symbol, source string
	}{
		{"api.d.ts", "api.d.ts:signature before", "export declare function before(): number;\n"},
		{"view.tsx", "view.before", "export function before() { return <main />; }\n"},
		{"module.js", "module.before", "export function before() { return 1; }\n"},
		{"entry.cjs", "entry.before", "function before() { return 1; }\n"},
	} {
		for _, change := range []string{"edit", "delete", "rename"} {
			t.Run(fixture.path+"/"+change, func(t *testing.T) {
				ctx := t.Context()
				root := t.TempDir()
				writeWorkspaceFile(t, root, fixture.path, fixture.source)
				database, err := store.NewLocalStore(filepath.Join(t.TempDir(), "world.db"))
				require.NoError(t, err)
				t.Cleanup(func() { _ = database.Close() })
				kernel, err := core.NewRealKernelWithWorkspace(root)
				require.NoError(t, err)
				scanner := NewScanner()
				opts := IncrementalOptions{SkipWhenUnchanged: true}
				_, err = scanner.Refresh(ctx, root, database, kernel, opts)
				require.NoError(t, err)
				original, err := EnsureDeepFactsInRoot(ctx, root, []string{fixture.path}, database, 1)
				require.NoError(t, err)
				require.NoError(t, ApplyDeepResult(kernel, database, original))
				findCompiledDefinition(t, kernel, fixture.path, fixture.symbol, 1)

				absolute := filepath.Join(root, fixture.path)
				switch change {
				case "edit":
					require.NoError(t, os.WriteFile(absolute, []byte(strings.ReplaceAll(fixture.source, "before", "after_")), 0o644))
				case "delete":
					require.NoError(t, os.Remove(absolute))
				case "rename":
					require.NoError(t, os.Rename(absolute, filepath.Join(root, "renamed"+filepath.Ext(fixture.path))))
				}
				result, err := scanner.Refresh(ctx, root, database, kernel, opts)
				require.NoError(t, err)
				require.False(t, result.Full)
				rows, _, err := database.LoadWorldFactsForFile(fixture.path, "deep")
				require.NoError(t, err)
				if len(rows) != 0 {
					t.Errorf("fast refresh kept %d deep SQLite rows for %s", len(rows), fixture.path)
				}
				live, err := kernel.Query("code_defines")
				require.NoError(t, err)
				for _, row := range live {
					if types.ExtractString(row.Args[0]) == fixture.path {
						t.Errorf("fast refresh kept live definition %s for %s", types.ExtractString(row.Args[1]), fixture.path)
					}
				}

				if change == "edit" {
					next, err := EnsureDeepFactsInRoot(ctx, root, []string{fixture.path}, database, 1)
					require.NoError(t, err)
					require.Equal(t, 1, next.FilesParsed)
					require.NoError(t, ApplyDeepResult(kernel, database, next))
					findCompiledDefinition(t, kernel, fixture.path, strings.ReplaceAll(fixture.symbol, "before", "after_"), 1)
				}
			})
		}
	}
}

func TestScriptFastProjectionRefreshValidatesDeepFingerprint(t *testing.T) {
	for _, scenario := range []struct {
		name     string
		retained bool
	}{
		{"same-content-current", true},
		{"same-content-obsolete-projection", false},
		{"different-content-current-projection", false},
		{"corrupt-evidence", false},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			ctx := t.Context()
			root := t.TempDir()
			const path = "api.d.ts"
			const ref = "api.d.ts:signature before"
			writeWorkspaceFile(t, root, path, "export declare function before(): number;\n")
			const sibling = "survivor.js"
			const siblingRef = "survivor.stable"
			writeWorkspaceFile(t, root, sibling, "export function stable() { return 0; }\n")
			database, err := store.NewLocalStore(filepath.Join(t.TempDir(), "world.db"))
			require.NoError(t, err)
			t.Cleanup(func() { _ = database.Close() })
			kernel, err := core.NewRealKernelWithWorkspace(root)
			require.NoError(t, err)
			scanner := NewScanner()
			opts := IncrementalOptions{SkipWhenUnchanged: true}
			_, err = scanner.Refresh(ctx, root, database, kernel, opts)
			require.NoError(t, err)
			original, err := EnsureDeepFactsInRoot(ctx, root, []string{path, sibling}, database, 1)
			require.NoError(t, err)
			require.NoError(t, ApplyDeepResult(kernel, database, original))
			findCompiledDefinition(t, kernel, path, ref, 1)
			findCompiledDefinition(t, kernel, sibling, siblingRef, 1)

			rows, fp, err := database.LoadWorldFactsForFile(path, "deep")
			require.NoError(t, err)
			projection := deepProjectionStamp(codemodel.LangTypeScript)
			raw, ok := strings.CutPrefix(fp, projection)
			require.True(t, ok)
			switch scenario.name {
			case "same-content-obsolete-projection":
				require.NoError(t, database.ReplaceWorldFactsForFile(path, "deep", raw, rows))
			case "different-content-current-projection":
				stamp, ok := parseContentFingerprint(raw)
				require.True(t, ok)
				stale := formatContentFingerprint(stamp, hashObservedBytes([]byte("different revision")))
				require.NoError(t, database.ReplaceWorldFactsForFile(path, "deep", projection+stale, rows))
			case "corrupt-evidence":
				_, err := database.GetDB().Exec("UPDATE world_facts SET args = X'FF' WHERE path = ? AND depth = 'deep'", path)
				require.NoError(t, err)
			}

			// Simulate a fast parser upgrade at identical source bytes.
			cache := NewFileCache(root)
			cache.markCompiledSymbols(physicalFixturePath(t, filepath.Join(root, path)), typeScriptSignatureFastVersion-1)
			require.NoError(t, cache.Save())
			result, err := scanner.Refresh(ctx, root, database, kernel, opts)
			require.NoError(t, err)
			require.Len(t, result.ChangedFiles, 1)
			actual, _, err := database.LoadWorldFactsForFile(path, "deep")
			require.NoError(t, err)
			if scenario.retained {
				require.ElementsMatch(t, rows, actual)
				findCompiledDefinition(t, kernel, path, ref, 1)
			} else {
				require.Empty(t, actual)
				findCompiledDefinition(t, kernel, path, ref, 0)
			}
			findCompiledDefinition(t, kernel, sibling, siblingRef, 1)
		})
	}
}
