package codedom_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"codenerd/internal/config"
	"codenerd/internal/tools"
	"codenerd/internal/tools/codedom"
	"codenerd/internal/world"

	"github.com/stretchr/testify/require"
)

// TypeScript 5.9.3 (NodeNext and Bundler) prefers the .ts/.mts/.cts source
// over the named output file. Native JavaScript still names the output.
func TestExplicitTypeScriptModuleTargetsThroughCodeDOM(t *testing.T) {
	for _, fixture := range []struct {
		name, typed, emitted string
	}{
		{"javascript", "feature.ts", "feature.js"},
		{"esm", "feature.mts", "feature.mjs"},
		{"commonjs", "feature.cts", "feature.cjs"},
		{"jsx", "feature.tsx", "feature.jsx"},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			const source = "export function readValue() { return 'typed'; }\n"
			const emitted = "export function readValue() { return 'emitted'; }\n"
			const client = "import { readValue } from './"
			const usage = "';\nexport function run() { return readValue(); }\n"
			typedClient := client + fixture.emitted + usage
			reg, root := structWorkspace(t, map[string]string{
				fixture.typed:      source,
				fixture.emitted:    emitted,
				"typed-client.ts":  typedClient,
				"native-client.js": typedClient,
			})
			callersOf := func(path string) string {
				return run(t, reg, "callers_of", map[string]any{"symbol": path + ":readValue"})
			}
			typedCallers := callersOf(fixture.typed)
			require.Contains(t, typedCallers, "typed-client.ts")
			require.Contains(t, typedCallers, "exact")
			require.NotContains(t, typedCallers, "native-client.js")
			emittedCallers := callersOf(fixture.emitted)
			require.Contains(t, emittedCallers, "native-client.js")
			require.NotContains(t, emittedCallers, "typed-client.ts")

			renamed := run(t, reg, "repoint", map[string]any{
				"from": fixture.typed + ":readValue", "to": "loadValue",
				"paths": []any{fixture.typed, "typed-client.ts"},
			})
			require.Contains(t, renamed, "typed-client.ts")
			require.Contains(t, readRel(t, root, fixture.typed), "function loadValue")
			require.Contains(t, readRel(t, root, "typed-client.ts"), "return loadValue()")
			require.Equal(t, emitted, readRel(t, root, fixture.emitted))
			require.Equal(t, typedClient, readRel(t, root, "native-client.js"))
		})
	}
}

func TestWarmModuleResolutionAgreesWithFreshRegisteredToolAfterTargetChanges(t *testing.T) {
	const emitted = "lib/feature.js"
	const source = "lib/feature.ts"
	const client = "consumer/run.ts"
	const body = "export function readValue() { return 1; }\n"
	reg, root := structWorkspace(t, map[string]string{
		emitted: body,
		client:  "import { readValue } from '../lib/feature.js';\nexport function run() { return readValue(); }\n",
	})
	warm := world.NewStructureIndex(root)
	query := func(index *world.StructureIndex, target string) string {
		t.Helper()
		codedom.RegisterStructureProvider(index.Provider())
		result := run(t, reg, "callers_of", map[string]any{"symbol": target + ":readValue"})
		content, _, _ := strings.Cut(result, "\n-- index: ")
		return content
	}
	initial := query(warm, emitted)
	require.Contains(t, initial, client)
	path := filepath.Join(root, filepath.FromSlash(source))
	require.NoError(t, os.WriteFile(path, []byte(body), 0o600))

	fresh := world.NewStructureIndex(root)
	for _, target := range []string{source, emitted} {
		require.Equal(t, query(fresh, target), query(warm, target))
	}
	require.Contains(t, query(warm, source), client)
	require.NotContains(t, query(warm, emitted), client)
	stats, err := warm.Refresh(t.Context())
	require.NoError(t, err)
	require.Zero(t, stats.Reparsed, "unchanged import resolution must reuse the parsed source")

	require.NoError(t, os.Remove(path))
	require.Equal(t, query(world.NewStructureIndex(root), emitted), query(warm, emitted))
	require.Contains(t, query(warm, emitted), client)
}

func TestWarmModuleResolutionRefreshesUpdatedTypeScriptAliases(t *testing.T) {
	const source = "src/read.ts"
	reg, root := structWorkspace(t, map[string]string{
		"tsconfig.json": `{"compilerOptions":{"paths":{"@worker":["./one"]}}}`,
		"one.ts":        "export function load() { return 1; }",
		"two.ts":        "export function load() { return 2; }",
		source:          "import { load } from '@worker';\nexport function read() { return load(); }",
	})
	query := func(target string) string {
		return run(t, reg, "callers_of", map[string]any{"symbol": target + ":load"})
	}
	require.Contains(t, query("one.ts"), source)
	require.NotContains(t, query("two.ts"), source)
	path := filepath.Join(root, "tsconfig.json")
	info, err := os.Stat(path)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, []byte(`{"compilerOptions":{"paths":{"@worker":["./two"]}}}`), 0o600))
	require.NoError(t, os.Chtimes(path, info.ModTime(), info.ModTime()))
	require.NotContains(t, query("one.ts"), source)
	require.Contains(t, query("two.ts"), source)
}

func TestExtensionlessESMCallersNeedBundlerResolutionEvidence(t *testing.T) {
	const body = "export function load() { return 1; }"
	const client = "import { load } from './feature';\nexport function read() { return load(); }"
	reg, root := structWorkspace(t, map[string]string{
		"package.json":            `{"type":"module"}`,
		"tsconfig.json":           `{"compilerOptions":{"module":"NodeNext"}}`,
		"feature/index.ts":        body,
		"consumer.mts":            client,
		"consumer.mjs":            client,
		"module-package.ts":       client,
		"module-package.js":       client,
		"nested/feature/index.ts": body,
		"nested/package.json":     `{"name":"commonjs-default"}`,
		"nested/consumer.ts":      client,
	})
	callers := func(target string) string {
		return run(t, reg, "callers_of", map[string]any{"symbol": target + ":load"})
	}
	strict := callers("feature/index.ts")
	for _, name := range []string{"consumer.mts", "consumer.mjs", "module-package.ts", "module-package.js"} {
		require.NotContains(t, strict, name)
	}
	require.Contains(t, callers("nested/feature/index.ts"), "nested/consumer.ts")

	configPath := filepath.Join(root, "tsconfig.json")
	require.NoError(t, os.Remove(configPath))
	unknown := callers("feature/index.ts")
	require.NotContains(t, unknown, "consumer.mts")
	require.NotContains(t, unknown, "consumer.mjs")
	require.NoError(t, os.WriteFile(configPath, []byte(`{"compilerOptions":{"moduleResolution":"Bundler"}}`), 0o600))
	bundled := callers("feature/index.ts")
	for _, name := range []string{"consumer.mts", "consumer.mjs", "module-package.ts", "module-package.js"} {
		require.Contains(t, bundled, name)
	}
	tools.SetSecretPathPatterns(append(config.DefaultSecretPaths(), "tsconfig.json"))
	t.Cleanup(func() { tools.SetSecretPathPatterns(config.DefaultSecretPaths()) })
	blocked := callers("feature/index.ts")
	require.NotContains(t, blocked, "consumer.mts")
	require.NotContains(t, blocked, "module-package.js")
}

func TestJavaScriptSyntaxDetectionKeepsStaticAndRequireResolutionSeparate(t *testing.T) {
	for _, withManifest := range []bool{false, true} {
		t.Run(fmt.Sprint(withManifest), func(t *testing.T) {
			files := map[string]string{
				"feature.js":  "export function load() { return 1; }",
				"static.js":   "import { load } from './feature';\nexport function run() { return load(); }",
				"required.js": "const { load } = require('./feature');\nfunction use() { return load(); }",
				"hybrid.js":   "const { load } = require('./feature');\nexport function use() { return load(); }",
			}
			if withManifest {
				files["package.json"] = `{"name":"untyped"}`
			}
			reg, _ := structWorkspace(t, files)
			result := run(t, reg, "callers_of", map[string]any{"symbol": "feature.js:load"})
			require.Contains(t, result, "required.js")
			require.NotContains(t, result, "static.js")
			require.NotContains(t, result, "hybrid.js")
		})
	}
}
