package codemodel

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestExplicitEmittedSuffixUsesImporterLanguageAndSourceFamily(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{
		"ts-dst.ts", "ts-dst.tsx", "ts-dst.js",
		"jsx-dst.ts", "jsx-dst.tsx", "jsx-dst.jsx",
		"esm-dst.mts", "esm-dst.ts", "cjs-dst.cts", "cjs-dst.ts",
		"types.d.mts", "types.d.cts", "types.d.ts",
		"wrong.ts", "only-native.js",
	} {
		require.NoError(t, os.WriteFile(filepath.Join(root, name), []byte("export const value = 1"), 0o600))
	}
	for _, fixture := range []struct{ file, spec, target string }{
		{"src.mts", "./ts-dst.js", "ts-dst.ts"},
		{"src.tsx", "./jsx-dst.jsx", "jsx-dst.tsx"},
		{"src.mts", "./esm-dst.mjs", "esm-dst.mts"},
		{"src.cts", "./cjs-dst.cjs", "cjs-dst.cts"},
		{"src.ts", "./types.mjs", "types.d.mts"},
		{"src.ts", "./types.cjs", "types.d.cts"},
		{"src.ts", "./types.js", "types.d.ts"},
		{"src.ts", "./wrong.mjs", ""},
		{"src.ts", "./wrong.cjs", ""},
		{"src.ts", "./only-native.js", "only-native.js"},
		{"src.mjs", "./ts-dst.js", "ts-dst.js"},
		{"src.cjs", "./ts-dst.js", "ts-dst.js"},
		{"src.jsx", "./jsx-dst.jsx", "jsx-dst.jsx"},
		{"src.js", "./wrong.js", ""},
	} {
		t.Run(fixture.file+":"+fixture.spec, func(t *testing.T) {
			source := "import { value } from '" + fixture.spec + "';\nexport function example() { return value; }"
			model, ok := ParseRootForStructure(fixture.file, filepath.Join(root, fixture.file), root, source)
			require.True(t, ok)
			require.True(t, model.Parsed, "%v", model.Errors)
			require.Len(t, model.Imports, 1)
			require.Equal(t, fixture.target, model.Imports[0].Resolved)
		})
	}
}
