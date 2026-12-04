package world

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"codenerd/internal/config"
	"codenerd/internal/core"
	"codenerd/internal/store"
	"codenerd/internal/tools"
	"codenerd/internal/types"
	"codenerd/internal/world/codemodel"

	"github.com/stretchr/testify/require"
)

func TestNPMManifestWorldProjectionAndRetirement(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	const manifest = "web/package.json"
	const script = manifest + ":scripts.test"
	const dependency = manifest + ":dependencies.%40scope%2Fpkg"
	const source = "{\n\"scripts\":{\"test\":\"original\"},\n\"dependencies\":{\"@scope/pkg\":\"workspace:*\"}}\n"
	writeWorkspaceFile(t, root, manifest, source)
	writeWorkspaceFile(t, root, "web/package-lock.json", source)
	writeWorkspaceFile(t, root, "web/other.json", source)

	factory := DefaultParserFactory(root)
	require.False(t, factory.HasParser("web/package-lock.json"))
	require.False(t, factory.HasParser("web/other.json"))
	require.False(t, IsDeepMappablePath("web/package-lock.json"))
	require.False(t, IsDeepMappablePath("web/other.json"))
	require.True(t, IsDeepMappablePath(manifest))
	abs := physicalFixturePath(t, filepath.Join(root, manifest))
	elems, err := factory.Parse(abs, []byte(source))
	require.NoError(t, err)
	require.Len(t, elems, 2)
	require.Equal(t, script, elems[0].Ref)
	require.Equal(t, `"test":"original"`, elems[0].Body)
	require.Equal(t, []ActionType{ActionView}, elems[0].Actions)

	db, err := store.NewLocalStore(filepath.Join(t.TempDir(), "world.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	kernel, err := core.NewRealKernelWithWorkspace(root)
	require.NoError(t, err)
	scanner := NewScanner()
	opts := IncrementalOptions{SkipWhenUnchanged: true}
	full, err := scanner.Refresh(ctx, root, db, kernel, opts)
	require.NoError(t, err)
	require.True(t, full.Full)

	fast := func(file string) (language string, refs []string) {
		t.Helper()
		rows, _, err := db.LoadWorldFactsForFile(file, "fast")
		require.NoError(t, err)
		for _, row := range rows {
			switch row.Predicate {
			case "file_topology":
				language = types.ExtractString(row.Args[2])
			case "symbol_graph":
				refs = append(refs, types.ExtractString(row.Args[0]))
			}
		}
		return language, refs
	}
	lang, refs := fast(manifest)
	require.Equal(t, "/json", lang)
	require.ElementsMatch(t, []string{script, dependency}, refs)
	_, refs = fast("web/package-lock.json")
	require.Empty(t, refs)
	_, refs = fast("web/other.json")
	require.Empty(t, refs)

	deep, err := EnsureDeepFactsInRoot(ctx, root, []string{manifest, "web/package-lock.json", "web/other.json"}, db, 1)
	require.NoError(t, err)
	require.Equal(t, 1, deep.FilesParsed)
	require.NoError(t, ApplyDeepResult(kernel, db, deep))
	findCompiledDefinition(t, kernel, manifest, script, 1)
	index := NewStructureIndex(root)
	symbols, _, err := index.Resolve(ctx, dependency)
	require.NoError(t, err)
	require.Len(t, symbols, 1)
	require.Equal(t, 3, symbols[0].StartLine)

	// The old source facts must retire when the new scan observes bad JSON.
	require.NoError(t, os.WriteFile(abs, []byte(`{"scripts":{"test":"broken"},}`), 0o644))
	changed, err := scanner.Refresh(ctx, root, db, kernel, opts)
	require.NoError(t, err)
	require.Contains(t, changed.ChangedFiles, abs)
	_, refs = fast(manifest)
	require.Empty(t, refs)
	deep, err = EnsureDeepFactsInRoot(ctx, root, []string{manifest}, db, 1)
	require.NoError(t, err)
	require.NoError(t, ApplyDeepResult(kernel, db, deep))
	rows, _, err := db.LoadWorldFactsForFile(manifest, "deep")
	require.NoError(t, err)
	require.Empty(t, rows)
	findCompiledDefinition(t, kernel, manifest, script, 0)
	status, err := index.FileStatus(ctx, manifest)
	require.NoError(t, err)
	require.False(t, status.Parsed)
	require.Len(t, status.LastGood, 2)
}

func TestNPMManifestSecretPathIsExcludedFromDeclarations(t *testing.T) {
	root := t.TempDir()
	const path = "private/package.json"
	const source = `{"scripts":{"secret":"sensitive"}}`
	writeWorkspaceFile(t, root, path, source)
	tools.SetSecretPathPatterns(append(config.DefaultSecretPaths(), path))
	t.Cleanup(func() { tools.SetSecretPathPatterns(config.DefaultSecretPaths()) })

	require.Empty(t, compiledFastFacts(path, []byte(source)))
	parsed, err := DefaultParserFactory(root).Parse(filepath.Join(root, path), []byte(source))
	require.NoError(t, err)
	require.Empty(t, parsed)
	deep, err := EnsureDeepFactsInRoot(t.Context(), root, []string{path}, nil, 1)
	require.NoError(t, err)
	require.Empty(t, deep.NewFacts)
	status, err := NewStructureIndex(root).FileStatus(t.Context(), path)
	require.NoError(t, err)
	require.False(t, status.Known)
}

func TestNPMManifestSpecSnapshotHashesRawFileAndMembers(t *testing.T) {
	root := t.TempDir()
	const file = "package.json"
	const scriptRef = file + ":scripts.build"
	const peerRef = file + ":dependencies.peer"
	const fileRef = file + ":header"
	source := "{\r\n\"scripts\":{\"build\":\r\n\"echo a  b\"},\"dependencies\":{\"peer\":\"1\"}}\r\n"
	writeWorkspaceFile(t, root, file, source)
	index := NewStructureIndex(root)
	snapshot := func() map[string]string {
		t.Helper()
		elements, files, _, _, err := index.SpecSnapshot(t.Context(), nil)
		require.NoError(t, err)
		require.Equal(t, []string{file}, files)
		out := make(map[string]string)
		for _, element := range elements {
			out[element.Ref] = element.Fingerprint
		}
		require.Len(t, out, 3)
		return out
	}
	original := snapshot()
	require.Equal(t, codemodel.Fingerprint(codemodel.LangNPMManifest, source), original[fileRef])
	require.Equal(t, codemodel.Fingerprint(codemodel.LangNPMManifest, "\"build\":\r\n\"echo a  b\""), original[scriptRef])

	spacing := strings.Replace(source, "a  b", "a b", 1)
	writeWorkspaceFile(t, root, file, spacing)
	edited := snapshot()
	require.NotEqual(t, original[fileRef], edited[fileRef])
	require.NotEqual(t, original[scriptRef], edited[scriptRef])
	require.Equal(t, original[peerRef], edited[peerRef])

	escape := strings.Replace(spacing, "a b", `a\u0020b`, 1)
	writeWorkspaceFile(t, root, file, escape)
	escaped := snapshot()
	require.NotEqual(t, edited[fileRef], escaped[fileRef])
	require.NotEqual(t, edited[scriptRef], escaped[scriptRef])
	require.Equal(t, edited[peerRef], escaped[peerRef])
}
