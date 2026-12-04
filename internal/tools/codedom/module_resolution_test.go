package codedom_test

import (
	"testing"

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
