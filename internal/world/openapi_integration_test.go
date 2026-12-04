package world

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"codenerd/internal/config"
	"codenerd/internal/core"
	"codenerd/internal/specs"
	"codenerd/internal/store"
	"codenerd/internal/tools"
	"codenerd/internal/types"
	"codenerd/internal/world/codemodel"

	"github.com/stretchr/testify/require"
)

func TestOpenAPIWorldProjectionAndRetirement(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	const file = "api/openapi.yml"
	const operation = file + ":paths/%2Fpets/get"
	const schema = file + ":schemas/Pet"
	const control = "api/ordinary.yaml"
	const oversized = "large/openapi.yaml"
	const source = "openapi: 3.1.0\ninfo: {title: Pets, version: '1'}\npaths:\n  /pets:\n    get: {responses: {'200': {description: OK}}}\ncomponents: {schemas: {Pet: {type: object}}}\n"
	writeWorkspaceFile(t, root, file, source)
	writeWorkspaceFile(t, root, control, source)
	writeWorkspaceFile(t, root, oversized, source+strings.Repeat(" ", codemodel.MaxOpenAPIBytes))

	factory := DefaultParserFactory(root)
	require.False(t, factory.HasParser(control))
	require.False(t, IsDeepMappablePath(control))
	require.True(t, factory.HasParser(file))
	require.True(t, IsDeepMappablePath(file))
	abs := physicalFixturePath(t, filepath.Join(root, file))
	elems, err := factory.Parse(abs, []byte(source))
	require.NoError(t, err)
	require.Len(t, elems, 2)
	require.Equal(t, operation, elems[0].Ref)
	require.Equal(t, "get: {responses: {'200': {description: OK}}}", elems[0].Body)
	require.Equal(t, []ActionType{ActionView}, elems[0].Actions)

	db, err := store.NewLocalStore(filepath.Join(t.TempDir(), "world.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	kernel, err := core.NewRealKernelWithWorkspace(root)
	require.NoError(t, err)
	scanner := NewScanner()
	opts := IncrementalOptions{SkipWhenUnchanged: true}
	initial, err := scanner.Refresh(ctx, root, db, kernel, opts)
	require.NoError(t, err)
	require.True(t, initial.Full)
	fast := func(path string) []string {
		t.Helper()
		rows, _, err := db.LoadWorldFactsForFile(path, "fast")
		require.NoError(t, err)
		var refs []string
		for _, row := range rows {
			if row.Predicate == "symbol_graph" {
				refs = append(refs, types.ExtractString(row.Args[0]))
			}
		}
		return refs
	}
	require.ElementsMatch(t, []string{operation, schema}, fast(file))
	require.Empty(t, fast(control))
	require.Empty(t, fast(oversized))

	deep, err := EnsureDeepFactsInRoot(ctx, root, []string{file, control, oversized}, db, 1)
	require.NoError(t, err)
	require.Equal(t, 1, deep.FilesParsed)
	require.NoError(t, ApplyDeepResult(kernel, db, deep))
	findCompiledDefinition(t, kernel, file, operation, 1)

	index := NewStructureIndex(root)
	symbols, _, err := index.Resolve(ctx, schema)
	require.NoError(t, err)
	require.Len(t, symbols, 1)
	require.Equal(t, 6, symbols[0].StartLine)
	status, err := index.FileStatus(ctx, oversized)
	require.NoError(t, err)
	require.False(t, status.Known)

	changedSource := strings.Replace(source, "    get: {responses:", "    put: {responses:", 1)
	require.NoError(t, os.WriteFile(abs, []byte(changedSource), 0o644))
	delta, err := scanner.Refresh(ctx, root, db, kernel, opts)
	require.NoError(t, err)
	require.False(t, delta.Full)
	require.Contains(t, delta.ChangedFiles, abs)
	require.ElementsMatch(t, []string{file + ":paths/%2Fpets/put", schema}, fast(file))
	findCompiledDefinition(t, kernel, file, operation, 0)

	require.NoError(t, os.WriteFile(abs, []byte(source+"openapi: 3.1.0\n"), 0o644))
	_, err = scanner.Refresh(ctx, root, db, kernel, opts)
	require.NoError(t, err)
	require.Empty(t, fast(file))
	status, err = index.FileStatus(ctx, file)
	require.NoError(t, err)
	require.False(t, status.Parsed)
	require.Len(t, status.LastGood, 2)
}

func TestOpenAPISpecSnapshotUsesRawSpansAndExcludesSecrets(t *testing.T) {
	root := t.TempDir()
	const file = "openapi.yaml"
	const op = "get:\r\n      summary: a  b\r\n      responses: {\"200\": {description: OK}}"
	const source = "openapi: 3.1.0\r\npaths:\r\n  /pets:\r\n    " + op + "\r\ncomponents: {schemas: {Pet: true}}\r\n"
	const private = "private/openapi.yaml"
	writeWorkspaceFile(t, root, file, source)
	writeWorkspaceFile(t, root, private, source)
	tools.SetSecretPathPatterns(append(config.DefaultSecretPaths(), private))
	t.Cleanup(func() { tools.SetSecretPathPatterns(config.DefaultSecretPaths()) })

	require.Empty(t, compiledFastFacts(private, []byte(source)))
	parsed, err := DefaultParserFactory(root).Parse(filepath.Join(root, private), []byte(source))
	require.NoError(t, err)
	require.Empty(t, parsed)
	deep, err := EnsureDeepFactsInRoot(t.Context(), root, []string{private}, nil, 1)
	require.NoError(t, err)
	require.Empty(t, deep.NewFacts)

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
	before := snapshot()
	const opRef = file + ":paths/%2Fpets/get"
	const schemaRef = file + ":schemas/Pet"
	require.Equal(t, codemodel.Fingerprint(codemodel.LangOpenAPI, source), before[file+":header"])
	require.Equal(t, codemodel.Fingerprint(codemodel.LangOpenAPI, op), before[opRef])
	writeWorkspaceFile(t, root, file, strings.Replace(source, "summary: a  b", "summary: a b", 1))
	after := snapshot()
	require.NotEqual(t, before[file+":header"], after[file+":header"])
	require.NotEqual(t, before[opRef], after[opRef])
	require.Equal(t, before[schemaRef], after[schemaRef])
}

func TestOpenAPISpecAnnotationReachesStore(t *testing.T) {
	const file = "api/openapi.json"
	const doc = "Docs/api.md"
	const operation = `"get":{"summary":"List pets","responses":{"200":{"description":"OK"}}}`
	const source = `{"openapi":"3.0.3","info":{"title":"Pets","version":"1"},"paths":{"/pets":{` + operation + `}}}`
	const ref = file + ":paths/%2Fpets/get"
	const section = "# Pets API\n<!-- implements: " + ref + " -->\n"
	stamp := time.Now().Add(-time.Hour)
	root := specWorkspace(t, map[string]string{
		doc: section, file: source, "oversized/openapi.yml": strings.Repeat(" ", codemodel.MaxOpenAPIBytes+1),
	}, stamp, stamp)
	kernel, err := core.NewRealKernelWithWorkspace(root)
	require.NoError(t, err)
	result, err := NewScanner().Refresh(t.Context(), root, nil, kernel, IncrementalOptions{})
	require.NoError(t, err)
	require.True(t, result.SpecMeasured)
	confirmations, err := specs.OpenStore(root).Load()
	require.NoError(t, err)
	link := specs.LinkKey{Spec: doc + ":Pets API", Code: ref}
	require.Equal(t, codemodel.Fingerprint(codemodel.LangOpenAPI, operation), confirmations[link].CodeFingerprint)
	_, err = NewSpecLinkConfirmer(kernel, root).ConfirmSpecLinkContext(t.Context(), link.Spec, link.Code)
	require.NoError(t, err)
}
