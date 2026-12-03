package world

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"codenerd/internal/core"
	"codenerd/internal/store"
	"codenerd/internal/types"

	"github.com/stretchr/testify/require"
)

func TestCompiledWorldDeclarationsRefreshAndPersist(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	files := []struct {
		path, language, identifier, source string
	}{
		{"native/worker.c", "/c", "OldC", "int OldC(void) { return 1; }\n"},
		{"native/worker_cpp.C", "/cpp", "OldCPP", "namespace app { struct Worker { int OldCPP() const { return 1; } }; }\n"},
		{"dotnet/Worker.cs", "/csharp", "OldCS", "namespace App { public class Worker { public int OldCS() => 1; } }\n"},
		{"java/Worker.java", "/java", "OldJava", "package app; class Worker { int OldJava() { return 1; } }\n"},
		{"rust/worker.rs", "/rust", "old_rust", "pub fn old_rust() -> i32 { 1 }\n"},
		{"ruby/worker.rb", "/ruby", "old_ruby", "class Worker\n  def self.old_ruby = 1\nend\n"},
		{"php/worker.php", "/php", "old_php", "<?php namespace App\\Api; class Worker { public function old_php() { return 1; } }\n"},
	}
	for _, fixture := range files {
		writeWorkspaceFile(t, root, fixture.path, fixture.source)
	}

	dbPath := filepath.Join(t.TempDir(), "world.db")
	db, err := store.NewLocalStore(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	kernel, err := core.NewRealKernelWithWorkspace(root)
	require.NoError(t, err)
	scanner := NewScanner()
	opts := IncrementalOptions{SkipWhenUnchanged: true}
	full, err := scanner.Refresh(ctx, root, db, kernel, opts)
	require.NoError(t, err)
	require.True(t, full.Full)
	index := NewStructureIndex(root)
	refs := make(map[string]string)
	for _, fixture := range files {
		outline, _, err := index.Outline(ctx, fixture.path)
		require.NoError(t, err)
		for _, symbol := range outline {
			if symbol.name == fixture.identifier {
				refs[fixture.path] = symbol.Ref
			}
		}
		require.NotEmpty(t, refs[fixture.path], fixture.path)
		_, calls, stats, err := index.Callees(ctx, refs[fixture.path])
		require.NoError(t, err)
		require.Empty(t, calls, "compiled calls are unresolved")
		require.NotEmpty(t, stats.Deficits)
		_, uses, stats, err := index.Uses(ctx, refs[fixture.path])
		require.NoError(t, err)
		require.Empty(t, uses, "compiled uses are unresolved")
		require.NotEmpty(t, stats.Deficits)
		hits, stats, err := index.FindText(ctx, fixture.identifier, "identifiers", fixture.path)
		require.NoError(t, err)
		require.Empty(t, hits, "compiled tokens cannot use the Mangle scanner")
		require.NotEmpty(t, stats.Deficits)

		fast, _, err := db.LoadWorldFactsForFile(fixture.path, "fast")
		require.NoError(t, err)
		var topology, declaration bool
		for _, f := range fast {
			if f.Predicate == "file_topology" {
				topology = types.ExtractString(f.Args[2]) == fixture.language &&
					types.ExtractString(f.Args[1]) == hashObservedBytes([]byte(fixture.source))
			}
			if f.Predicate == "symbol_graph" && types.ExtractString(f.Args[0]) == refs[fixture.path] {
				declaration = strings.Contains(types.ExtractString(f.Args[4]), fixture.identifier)
			}
			require.NotEqual(t, "dependency_link", f.Predicate)
			require.NotEqual(t, "code_calls", f.Predicate)
		}
		require.True(t, topology && declaration, fixture.path)
	}

	// A legacy manifest may know all hashes yet have no declaration coverage.
	cache := NewFileCache(root)
	for _, fixture := range files {
		cache.markCompiledSymbols(physicalFixturePath(t, filepath.Join(root, filepath.FromSlash(fixture.path))), compiledSymbolVersion-1)
	}
	require.NoError(t, cache.Save())
	migration, err := scanner.Refresh(ctx, root, db, kernel, opts)
	require.NoError(t, err)
	require.Len(t, migration.ChangedFiles, len(files))
	unchanged, err := scanner.Refresh(ctx, root, db, kernel, opts)
	require.NoError(t, err)
	require.True(t, unchanged.Unchanged)

	paths := make([]string, 0, len(files))
	for _, fixture := range files {
		paths = append(paths, fixture.path)
	}
	deep, err := EnsureDeepFactsInRoot(ctx, root, paths, db, 2)
	require.NoError(t, err)
	require.NoError(t, ApplyDeepResult(kernel, db, deep))
	for _, fixture := range files {
		findCompiledDefinition(t, kernel, fixture.path, refs[fixture.path], 1)
	}
	require.NoError(t, db.Close())
	db, err = store.NewLocalStore(dbPath)
	require.NoError(t, err)
	reused, err := EnsureDeepFactsInRoot(ctx, root, paths, db, 2)
	require.NoError(t, err)
	require.Zero(t, reused.FilesParsed)
	require.NoError(t, ApplyDeepResult(kernel, db, reused))

	javaPath := files[3].path
	oldFacts, fp, err := db.LoadWorldFactsForFile(javaPath, "deep")
	require.NoError(t, err)
	_, stamp, ok := strings.Cut(fp, "|")
	require.True(t, ok, fp)
	require.NoError(t, db.ReplaceWorldFactsForFile(javaPath, "deep", "codemodel1|"+stamp, oldFacts))
	// Reload the manifest after the first migration. The source is unchanged,
	// but old deep rows cannot claim coverage under the current extractor.
	cache = NewFileCache(root)
	for _, fixture := range files {
		cache.markCompiledSymbols(physicalFixturePath(t, filepath.Join(root, filepath.FromSlash(fixture.path))), compiledSymbolVersion-1)
	}
	require.NoError(t, cache.Save())
	_, err = scanner.Refresh(ctx, root, db, kernel, opts)
	require.NoError(t, err)
	findCompiledDefinition(t, kernel, javaPath, refs[javaPath], 0)
	retained, _, err := db.LoadWorldFactsForFile(javaPath, "deep")
	require.NoError(t, err)
	require.Empty(t, retained)
	findCompiledDefinition(t, kernel, files[2].path, refs[files[2].path], 1)

	reindexed, err := EnsureDeepFactsInRoot(ctx, root, []string{javaPath}, db, 1)
	require.NoError(t, err)
	require.Equal(t, 1, reindexed.FilesParsed)
	require.NoError(t, ApplyDeepResult(kernel, db, reindexed))

	java := files[3]
	edited := strings.Replace(java.source, java.identifier, "NewJava", 1)
	require.NoError(t, os.WriteFile(filepath.Join(root, java.path), []byte(edited), 0o644))
	ruby := files[5]
	rubyAbs := filepath.Join(root, ruby.path)
	rubyStat, err := os.Stat(rubyAbs)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(rubyAbs, []byte(strings.Replace(ruby.source, ruby.identifier, "new_ruby", 1)), 0o644))
	require.NoError(t, os.Chtimes(rubyAbs, rubyStat.ModTime(), rubyStat.ModTime()))
	php := files[6]
	phpAbs := filepath.Join(root, php.path)
	phpStat, err := os.Stat(phpAbs)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(phpAbs, []byte(strings.Replace(php.source, php.identifier, "new_php", 1)), 0o644))
	require.NoError(t, os.Chtimes(phpAbs, phpStat.ModTime(), phpStat.ModTime()))
	require.NoError(t, os.Remove(filepath.Join(root, files[2].path)))
	_, err = NewScanner().Refresh(ctx, root, db, kernel, opts)
	require.NoError(t, err)
	findCompiledDefinition(t, kernel, java.path, refs[java.path], 0)
	findCompiledDefinition(t, kernel, ruby.path, refs[ruby.path], 0)
	rubyRows, _, err := db.LoadWorldFactsForFile(ruby.path, "fast")
	require.NoError(t, err)
	require.True(t, slices.ContainsFunc(rubyRows, func(f store.WorldFactInput) bool {
		return f.Predicate == "symbol_graph" && types.ExtractString(f.Args[0]) == ruby.path+":Worker.self.new_ruby"
	}))
	findCompiledDefinition(t, kernel, php.path, refs[php.path], 0)
	phpRef := php.path + ":App.Api.Worker.new_php"
	phpRows, _, err := db.LoadWorldFactsForFile(php.path, "fast")
	require.NoError(t, err)
	require.True(t, slices.ContainsFunc(phpRows, func(f store.WorldFactInput) bool {
		return f.Predicate == "symbol_graph" && f.Args[0] == phpRef
	}))
	require.NoError(t, os.Remove(phpAbs))
	_, err = NewScanner().Refresh(ctx, root, db, kernel, opts)
	require.NoError(t, err)
	phpRows, _, err = db.LoadWorldFactsForFile(php.path, "fast")
	require.NoError(t, err)
	require.Empty(t, phpRows)
	findCompiledDefinition(t, kernel, files[2].path, refs[files[2].path], 0)
	rows, _, err := db.LoadWorldFactsForFile(files[2].path, "fast")
	require.NoError(t, err)
	require.Empty(t, rows)
	rows, _, err = db.LoadWorldFactsForFile(java.path, "deep")
	require.NoError(t, err)
	require.Empty(t, rows)
	newOutline, _, err := index.Outline(ctx, java.path)
	require.NoError(t, err)
	foundNew := false
	for _, sym := range newOutline {
		foundNew = foundNew || sym.name == "NewJava"
		require.NotEqual(t, java.identifier, sym.name)
	}
	require.True(t, foundNew)
	rows, _, err = db.LoadWorldFactsForFile(java.path, "fast")
	require.NoError(t, err)
	var sawNew bool
	for _, row := range rows {
		if row.Predicate == "symbol_graph" {
			id := types.ExtractString(row.Args[0])
			require.NotContains(t, id, java.identifier)
			sawNew = sawNew || strings.Contains(id, "NewJava")
		}
	}
	require.True(t, sawNew)
}

func findCompiledDefinition(t *testing.T, kernel *core.RealKernel, path, id string, count int) {
	t.Helper()
	rows, err := kernel.Query("code_defines")
	require.NoError(t, err)
	n := 0
	for _, row := range rows {
		if types.ExtractString(row.Args[0]) == path && types.ExtractString(row.Args[1]) == id {
			n++
		}
	}
	require.Equal(t, count, n, "%s %s", path, id)
}

func TestCompiledWorldRecordComponentsAndBareNames(t *testing.T) {
	root := t.TempDir()
	const path = "java/Entry.java"
	const source = "record Entry(int value, String... tags) {\n" +
		"    Entry {}\n" +
		"    int read() { return value; }\n" +
		"    int read(int other) { return other; }\n" +
		"}\n"
	writeWorkspaceFile(t, root, path, source)
	outline, _, err := NewStructureIndex(root).Outline(t.Context(), path)
	require.NoError(t, err)
	ids := make(map[string]string)
	for _, symbol := range outline {
		ids[symbol.Ref] = SymbolBareName(symbol.Ref)
	}
	for _, name := range []string{"value", "tags"} {
		id := path + ":Entry." + name
		require.Equal(t, name, ids[id])
		for _, group := range [][]core.Fact{compiledFastFacts(path, []byte(source)), compiledDeepFacts(path, []byte(source))} {
			require.True(t, slices.ContainsFunc(group, func(fact core.Fact) bool {
				return fact.Args[0] == id || fact.Args[1] == id
			}), id)
		}
	}
	require.NotContains(t, ids, path+":Entry.other")
	require.Equal(t, "read", ids[path+":Entry.read#1"])
	require.Equal(t, "read", ids[path+":Entry.read#2"])
}

func TestCompiledCodeElementFactsShareWorldDeclarationIdentity(t *testing.T) {
	root := t.TempDir()
	scope := NewCodeElementFacts(root)
	for _, tc := range []struct {
		path, key, source string
	}{
		{"native/app.c", "work", "int work(void) { return 1; }\n"},
		{"native/app_cpp.C", "app.Worker.run", "namespace app { struct Worker { int run() { return 1; } }; }\n"},
		{"dotnet/App.cs", "App.Worker.Run", "namespace App { class Worker { int Run() => 1; } }\n"},
		{"java/Entry.java", "Entry.value", "record Entry(int value) {}\n"},
		{"ruby/app.rb", "App.Worker.self.run", "module App\n  class Worker\n    def self.run = 17\n  end\nend\n"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			t.Parallel()
			writeWorkspaceFile(t, root, tc.path, tc.source)
			ref := tc.path + ":" + tc.key
			facts, err := scope.FileFacts(tc.path)
			require.NoError(t, err)
			require.True(t, slices.ContainsFunc(facts, func(f core.Fact) bool {
				return f.Predicate == "code_element" && f.Args[0] == ref && f.Args[2] == tc.path
			}), ref)
			require.True(t, slices.ContainsFunc(compiledFastFacts(tc.path, []byte(tc.source)), func(f core.Fact) bool {
				return f.Predicate == "symbol_graph" && f.Args[0] == ref
			}), ref)
			for _, f := range facts {
				if f.Predicate == "code_interactable" {
					require.Equal(t, "/view", f.Args[1])
				}
				require.NotEqual(t, "code_calls", f.Predicate)
			}
		})
	}
}

func TestOpenCompiledFileScopeContainsOnlyObservedFile(t *testing.T) {
	root := t.TempDir()
	const path = "native/app.C"
	writeWorkspaceFile(t, root, path, "namespace app { struct Worker {}; }")
	writeWorkspaceFile(t, root, "native/unrelated.C", "int other() { return 1; }")
	scope := NewFileScope(root)
	require.NoError(t, scope.Open(filepath.Join(root, path)))
	facts := scope.ScopeFacts()
	require.True(t, slices.ContainsFunc(facts, func(f core.Fact) bool {
		return f.Predicate == "code_element" && f.Args[0] == path+":app.Worker"
	}))
	for _, f := range facts {
		if f.Predicate == "file_in_scope" {
			require.Equal(t, path, f.Args[0])
			require.Equal(t, "/cpp", f.Args[2])
		}
	}
}

func TestOpenRubyFileScopeContainsOnlyObservedFile(t *testing.T) {
	root := t.TempDir()
	const path = "runtime.v2/app.rb"
	writeWorkspaceFile(t, root, path, "module App\n  def self.run = 17\nend\n")
	writeWorkspaceFile(t, root, "runtime.v2/unrelated.rb", "def other = 18\n")
	scope := NewFileScope(root)
	require.NoError(t, scope.Open(filepath.Join(root, path)))
	require.Equal(t, []string{filepath.Join(root, filepath.FromSlash(path))}, scope.InScope)
	facts := scope.ScopeFacts()
	require.True(t, slices.ContainsFunc(facts, func(f core.Fact) bool {
		return f.Predicate == "code_element" && f.Args[0] == path+":App.self.run"
	}))
	require.True(t, slices.ContainsFunc(facts, func(f core.Fact) bool {
		return f.Predicate == "file_in_scope" && f.Args[0] == path && f.Args[2] == "/ruby"
	}))
}

func TestOpenPHPFileScopeContainsOnlyObservedFile(t *testing.T) {
	root := t.TempDir()
	const path = "runtime.v2/app.PHP"
	writeWorkspaceFile(t, root, path, "<?php namespace App\\Api; function run() { return 17; }")
	writeWorkspaceFile(t, root, "runtime.v2/unrelated.php", "<?php function other() {}")
	scope := NewFileScope(root)
	require.NoError(t, scope.Open(filepath.Join(root, path)))
	require.Equal(t, []string{filepath.Join(root, filepath.FromSlash(path))}, scope.InScope)
	facts := scope.ScopeFacts()
	require.True(t, slices.ContainsFunc(facts, func(f core.Fact) bool {
		return f.Predicate == "code_element" && f.Args[0] == path+":App.Api.run"
	}))
	require.True(t, slices.ContainsFunc(facts, func(f core.Fact) bool {
		return f.Predicate == "file_in_scope" && f.Args[0] == path && f.Args[2] == "/php"
	}))
}

func TestSQLProjectsDeclarationsOverLegacyWorldCache(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	const path = "db/schema.sql"
	const source = "CREATE TABLE main.\"thing.x\" (v INTEGER);\r\n" +
		"CREATE VIEW main.summary AS SELECT v FROM main.\"thing.x\";\r" +
		"CREATE INDEX idx ON \"thing.x\" (v);\nSELECT v FROM reference_only;"
	writeWorkspaceFile(t, root, path, source)
	db, err := store.NewLocalStore(filepath.Join(t.TempDir(), "world.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	kernel, err := core.NewRealKernelWithWorkspace(root)
	require.NoError(t, err)
	config := DefaultScannerConfig()
	config.MaxASTFileBytes = int64(len(source) - 1)
	scanner := NewScannerWithConfig(config)
	opts := IncrementalOptions{SkipWhenUnchanged: true}
	_, err = scanner.Refresh(ctx, root, db, kernel, opts)
	require.NoError(t, err)
	aboveCap, _, err := db.LoadWorldFactsForFile(path, "fast")
	require.NoError(t, err)
	require.False(t, slices.ContainsFunc(aboveCap, func(f store.WorldFactInput) bool {
		return f.Predicate == "symbol_graph"
	}))
	// The scanner compares the configured limit with raw disk bytes. The
	// normalized model is smaller than this fixture's raw file size.
	config.MaxASTFileBytes = int64(len(source))
	scanner = NewScannerWithConfig(config)

	// Version zero is how the scanner recorded SQL before it had the
	// declaration projection. Seed an unversioned deep row, too.
	cache := NewFileCache(root)
	cache.markCompiledSymbols(physicalFixturePath(t, filepath.Join(root, path)), 0)
	require.NoError(t, cache.Save())
	require.NoError(t, db.ReplaceWorldFactsForFile(path, "deep", "legacy", []store.WorldFactInput{
		{Predicate: "code_defines", Args: []any{path, path + ":wrong", core.MangleAtom("/function"), int64(1), int64(1)}},
	}))
	refresh, err := scanner.Refresh(ctx, root, db, kernel, opts)
	require.NoError(t, err)
	require.NotEmpty(t, refresh.ChangedFiles)
	retired, _, err := db.LoadWorldFactsForFile(path, "deep")
	require.NoError(t, err)
	require.Empty(t, retired)

	fast, _, err := db.LoadWorldFactsForFile(path, "fast")
	require.NoError(t, err)
	var declarationIDs []string
	var topologyHash string
	for _, f := range fast {
		switch f.Predicate {
		case "file_topology":
			topologyHash = types.ExtractString(f.Args[1])
		case "symbol_graph":
			declarationIDs = append(declarationIDs, types.ExtractString(f.Args[0]))
		case "dependency_link", "code_calls":
			t.Errorf("SQL received unsupported %s fact", f.Predicate)
		}
	}
	require.Equal(t, hashObservedBytes([]byte(source)), topologyHash)
	require.ElementsMatch(t, []string{
		path + `:main."thing.x"`, path + ":main.summary", path + `:"thing.x".idx`,
	}, declarationIDs)
	deep, err := EnsureDeepFactsInRoot(ctx, root, []string{path}, db, 1)
	require.NoError(t, err)
	require.Equal(t, 1, deep.FilesParsed)
	require.NoError(t, ApplyDeepResult(kernel, db, deep))
	_, fingerprint, err := db.LoadWorldFactsForFile(path, "deep")
	require.NoError(t, err)
	stamp, ok := parseContentFingerprint(strings.TrimPrefix(fingerprint, compiledSymbolStamp))
	require.True(t, ok)
	require.Equal(t, hashObservedBytes([]byte(source)), stamp.hash)
	for _, ref := range declarationIDs {
		findCompiledDefinition(t, kernel, path, ref, 1)
	}
	index := NewStructureIndex(root)
	target, uses, stats, err := index.Uses(ctx, path+":main.summary")
	require.NoError(t, err)
	require.Equal(t, "view", target.Kind)
	require.Empty(t, uses)
	require.NotEmpty(t, stats.Deficits)

	facts, err := NewCodeElementFacts(root).FileFacts(path)
	require.NoError(t, err)
	var interactions []string
	for _, fact := range facts {
		if fact.Predicate == "code_interactable" {
			require.Equal(t, "/view", fact.Args[1])
			interactions = append(interactions, types.ExtractString(fact.Args[0]))
		}
		require.NotEqual(t, "code_calls", fact.Predicate)
	}
	require.ElementsMatch(t, declarationIDs, interactions)
	for _, f := range deep.NewFacts {
		require.Equal(t, "code_defines", f.Predicate)
	}
	reuse, err := EnsureDeepFactsInRoot(ctx, root, []string{path}, db, 1)
	require.NoError(t, err)
	require.Zero(t, reuse.FilesParsed)
}
