package retrieval

import (
	"codenerd/internal/types"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for rel, body := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func relAll(t *testing.T, root string, paths []string) []string {
	t.Helper()
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		physical, err := filepath.EvalSymlinks(p)
		if err != nil {
			t.Fatal(err)
		}
		rel, err := filepath.Rel(root, physical)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, filepath.ToSlash(rel))
	}
	slices.Sort(out)
	return out
}

// Tier 3 follows TypeScript/JavaScript relative specifiers the way tsc and a
// bundler resolve them, and never a package from node_modules or a path
// outside the workspace.
func TestImportNeighbors_TypeScriptRelativeSpecifiers(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"src/app.ts": `import { render } from "./view";
import type { Model } from '../lib/model';
export * from "./widgets";
import "./polyfill.js";
const legacy = require("./legacy");
import React from "react";
import secret from "../../outside";
`,
		"src/view.tsx":          "export const render = 1\n",
		"lib/model.ts":          "export type Model = {}\n",
		"src/widgets/index.ts":  "export {}\n",
		"src/polyfill.ts":       "export {}\n",
		"src/legacy.js":         "module.exports = {}\n",
		"node_modules/react.js": "module.exports = {}\n",
		"src/unrelated.ts":      "export {}\n",
	})
	b := NewTieredContextBuilder(&TieredContextConfig{WorkDir: root})
	got := relAll(t, root, b.importNeighbors(filepath.Join(root, "src/app.ts")))
	want := []string{"lib/model.ts", "src/legacy.js", "src/polyfill.ts", "src/view.tsx", "src/widgets/index.ts"}
	if !slices.Equal(got, want) {
		t.Fatalf("TS import neighbours = %v, want %v", got, want)
	}
}

// Tier 3 follows Rust `mod` declarations and `use crate::` / `use super::`
// paths to the module files that define them, and no external crate.
func TestImportNeighbors_RustModulesAndUsePaths(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"src/lib.rs": `pub mod billing;
mod util;
use crate::billing::refund::process;
use serde::Serialize;
`,
		"src/billing.rs":        "pub mod refund;\nuse super::util::round;\n",
		"src/billing/refund.rs": "pub fn process() {}\n",
		"src/util/mod.rs":       "pub fn round() {}\n",
		"src/unrelated.rs":      "\n",
	})
	b := NewTieredContextBuilder(&TieredContextConfig{WorkDir: root})

	got := relAll(t, root, b.importNeighbors(filepath.Join(root, "src/lib.rs")))
	want := []string{"src/billing.rs", "src/billing/refund.rs", "src/util/mod.rs"}
	if !slices.Equal(got, want) {
		t.Fatalf("lib.rs import neighbours = %v, want %v", got, want)
	}
	got = relAll(t, root, b.importNeighbors(filepath.Join(root, "src/billing.rs")))
	want = []string{"src/billing/refund.rs", "src/util/mod.rs"}
	if !slices.Equal(got, want) {
		t.Fatalf("billing.rs import neighbours = %v, want %v", got, want)
	}
}

// End to end: an issue naming a TS file gets its import neighbours as Tier 3.
// Before, Tier 3 resolved Go and Python only and was empty here.
func TestBuildContext_TypeScriptIssueFillsTheImportTier(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"src/checkout.ts": "import { total } from \"./pricing\";\nexport const checkout = () => total();\n",
		"src/pricing.ts":  "export const total = () => 0;\n",
	})
	b := NewTieredContextBuilder(&TieredContextConfig{WorkDir: root})
	// "amount" is in neither file: pricing.ts must arrive through the import,
	// not through a domain-term keyword hit.
	tc, err := b.BuildContext(context.Background(), "checkout.ts computes the wrong amount")
	if err != nil {
		t.Fatal(err)
	}
	var tier3 []string
	for _, f := range tc.Files {
		if f.Tier == 3 {
			tier3 = append(tier3, f.FilePath)
		}
	}
	if got := relAll(t, root, tier3); !slices.Equal(got, []string{"src/pricing.ts"}) {
		t.Fatalf("Tier 3 = %v, want the file checkout.ts imports", got)
	}
}

func TestImportNeighborsRelativeECMAScriptDialect(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"app.ts":         "import './widget.js'; import './x.mjs'; import './y.cjs'; import './wrong.cjs';",
		"app.js":         "import './widget.js'; import './only-source.js'; import './implicit';",
		"strict.mts":     "import './implicit'; import './x.mjs';",
		"common.cts":     "import './implicit'; import './y.cjs';",
		"require.js":     "require('./implicit');",
		"widget.js":      "export const widget = 1;",
		"widget.ts":      "export const widget = 2;",
		"only-source.ts": "export const root = 3;",
		"wrong.ts":       "export {};",
		"x.mts":          "export {};",
		"x.mjs":          "export {};",
		"y.cts":          "export {};",
		"y.cjs":          "module.exports = {};",
		"implicit.ts":    "export {};",
	})
	b := NewTieredContextBuilder(&TieredContextConfig{WorkDir: root})
	expect := func(path string, want ...string) {
		t.Helper()
		got := relAll(t, root, b.importNeighbors(filepath.Join(root, path)))
		if !slices.Equal(got, want) {
			t.Errorf("%s: got %v, want %v", path, got, want)
		}
	}
	expect("app.ts", "widget.ts", "x.mts", "y.cts")
	expect("app.js", "widget.js")
	expect("strict.mts", "x.mts")
	expect("common.cts", "implicit.ts", "y.cts")
	expect("require.js", "implicit.ts")
	writeTree(t, root, map[string]string{
		".nerdignore":         "config/\n",
		"tsconfig.json":       `{"extends":"./config/options"}`,
		"config/options.json": `{"compilerOptions":{"moduleResolution":"bundler"}}`,
	})
	expect("strict.mts", "x.mts")
	writeTree(t, root, map[string]string{
		"tsconfig.json": `{"compilerOptions":{"moduleResolution":"bundler"}}`,
	})
	expect("strict.mts", "implicit.ts", "x.mts")
}

func TestImportNeighborsReadAuthoredECMAScriptSpecifiers(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"app.ts": `// require('./comment.js')
const text = "import './string.js'";
const template = ` + "`" + `import("./template.js") ${import('./interpolation.js')}` + "`" + `;
loader.require("./method.js");
import { value }
    from
    "./real.js";
export { value as exported } from
    "./reexport.js";
import(
    './dynamic.js'
);
require(
    /* actual */
    "./common.js"
);
import(` + "`" + `./computed${name}.js` + "`" + `);
import alias = require("./alias.js");
`,
		"mixed.js": `import './real.js'; require('./common');`,
	}
	for _, name := range []string{
		"comment", "string", "template", "method", "interpolation", "real", "reexport", "dynamic", "common", "computed", "alias",
	} {
		files[name+".js"] = "export const value = 1;"
	}
	writeTree(t, root, files)
	b := NewTieredContextBuilder(&TieredContextConfig{WorkDir: root})
	got := relAll(t, root, b.importNeighbors(filepath.Join(root, "app.ts")))
	want := []string{"alias.js", "common.js", "dynamic.js", "interpolation.js", "real.js", "reexport.js"}
	if !slices.Equal(got, want) {
		t.Fatalf("authored module findings = %v, want %v", got, want)
	}
	mixed := relAll(t, root, b.importNeighbors(filepath.Join(root, "mixed.js")))
	if !slices.Equal(mixed, []string{"real.js"}) {
		t.Fatalf("mixed JavaScript applied CommonJS implicit lookup: %v", mixed)
	}
}

func TestImportNeighborsDoNotCompleteTruncatedModuleRequests(t *testing.T) {
	root := t.TempDir()
	before := "import './complete.js';\n"
	requestAtLimit := "import('./cut.js'"
	padding := strings.Repeat(" ", importScanLimit-len(before)-len(requestAtLimit))
	common := "require('./after'); import('./complete.js');\n"
	beyond := strings.Repeat(" ", importScanLimit)
	writeTree(t, root, map[string]string{
		"app.ts":      before + padding + requestAtLimit + ")\nimport './after.js';",
		"unknown.js":  common + beyond + "export const late = true;",
		"exact.js":    common + strings.Repeat(" ", importScanLimit-len(common)),
		"known.cjs":   common + beyond,
		"known.mjs":   common + beyond,
		"complete.js": "export {};",
		"cut.js":      "export {};",
		"after.js":    "export {};",
	})
	b := NewTieredContextBuilder(&TieredContextConfig{WorkDir: root})
	for _, tc := range []struct {
		path string
		want []string
	}{
		{path: "app.ts", want: []string{"complete.js"}},
		{path: "unknown.js", want: []string{"complete.js"}},
		{path: "exact.js", want: []string{"after.js", "complete.js"}},
		{path: "known.cjs", want: []string{"after.js", "complete.js"}},
		{path: "known.mjs", want: []string{"complete.js"}},
	} {
		got := relAll(t, root, b.importNeighbors(filepath.Join(root, tc.path)))
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: imports at observation bound = %v, want %v", tc.path, got, tc.want)
		}
	}
}

func TestBuildContextDeduplicatesImportsUnderAliasedWorkspace(t *testing.T) {
	root := t.TempDir()
	alias := filepath.Join(t.TempDir(), "workspace")
	if err := os.Symlink(root, alias); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("host could not create a directory symlink: %v", err)
		}
		t.Fatal(err)
	}
	writeTree(t, root, map[string]string{
		".nerdignore":    "hidden.ts\n",
		"src/app.ts":     "import './already.js'; import './fresh.js'; import '../hidden.js';",
		"src/already.ts": "export {};",
		"src/fresh.ts":   "export {};",
		"hidden.ts":      "export {};",
	})
	cfg := DefaultTieredContextConfig(alias)
	cfg.Tier2Budget, cfg.Tier4Budget = 0, 0
	b := NewTieredContextBuilder(cfg)
	result, err := b.BuildContext(t.Context(), "src/app.ts and src/already.ts")
	if err != nil {
		t.Fatal(err)
	}
	if result.Tier1Count != 2 {
		t.Fatalf("fixture did not select both relative mentions: %+v", result.ResolvedMentions)
	}
	var third []ContextFile
	for _, file := range result.Files {
		if file.Tier == 3 {
			third = append(third, file)
		}
	}
	if len(third) != 1 || third[0].FilePath != filepath.Join(alias, "src", "fresh.ts") ||
		!slices.Equal(third[0].ImportedBy, []string{filepath.Join(alias, "src", "app.ts")}) {
		t.Errorf("aliased build returned wrong Tier 3 rows: %+v", third)
	}
	found := false
	for _, fact := range TieredContextFacts("alias-issue", result, alias) {
		if fact.Predicate == "tiered_context_file" && types.ExtractString(fact.Args[1]) == "src/fresh.ts" {
			found = true
		}
	}
	if !found {
		t.Errorf("Tier 3 did not publish a workspace-relative file fact: %+v", third)
	}
	if got := relAll(t, root, b.importNeighbors("src/app.ts")); !slices.Equal(got, []string{"src/already.ts", "src/fresh.ts"}) {
		t.Errorf("relative Tier 3 seed: got %v", got)
	}
}
