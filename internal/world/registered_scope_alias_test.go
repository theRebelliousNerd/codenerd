package world

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"codenerd/internal/core"

	"github.com/stretchr/testify/require"
)

func TestRegisteredParsersKeepWorkspaceIdentityAcrossRootSpellings(t *testing.T) {
	root := physicalFixturePath(t, t.TempDir())
	alias := filepath.Join(t.TempDir(), "workspace")
	makeRegisteredScopeAlias(t, root, alias)
	factory := DefaultParserFactory(alias)

	for _, fixture := range []struct {
		name, file, source, ref, predicate string
	}{
		{"python", "app/widget.py", "class Widget:\n    pass\n", "py:app/widget.py:Widget", "py_class"},
		{"typescript", "app/widget.ts", "class Widget {}\n", "ts:app/widget.ts:Widget", "ts_class"},
		{"javascript", "app/widget.js", "class Widget {}\n", "ts:app/widget.js:Widget", "ts_class"},
		{"rust", "app/widget.rs", "struct Widget {}\n", "rs:app/widget.rs:Widget", "rs_struct"},
		{"go", "app/widget.go", "package app\ntype Widget struct{}\n", "struct:app.Widget", "go_struct"},
		{"mangle", "app/widget.mg", "Decl widget(X).\n", "decl:widget/1", "mg_decl"},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			physical := writeWorkspaceFile(t, root, fixture.file, fixture.source)
			for _, spelling := range []struct{ name, path string }{
				{"lexical", filepath.Join(alias, filepath.FromSlash(fixture.file))},
				{"relative", filepath.FromSlash(fixture.file)},
				{"physical", physical},
			} {
				t.Run(spelling.name, func(t *testing.T) {
					registered := factory.GetParser(spelling.path)
					require.NotNil(t, registered)
					elements, err := registered.Parse(spelling.path, []byte(fixture.source))
					require.NoError(t, err)
					require.Len(t, elements, 1)
					require.Equal(t, fixture.ref, elements[0].Ref)
					require.Equal(t, spelling.path, elements[0].File)
					expected := core.Fact{Predicate: fixture.predicate, Args: []any{fixture.ref}}
					if fixture.name == "mangle" {
						expected.Args = append(expected.Args, "widget")
					}
					require.Contains(t, registered.EmitLanguageFacts(elements), expected)
					result, err := factory.ParseWithFacts(spelling.path, []byte(fixture.source))
					require.NoError(t, err)
					require.Equal(t, elements, result.Elements)
					require.Contains(t, result.LanguageFacts, expected)
				})
			}
		})
	}
}

func TestRegisteredScopeKeepsFileFactsRelativeAcrossRootSpellings(t *testing.T) {
	root := physicalFixturePath(t, t.TempDir())
	alias := filepath.Join(t.TempDir(), "workspace")
	makeRegisteredScopeAlias(t, root, alias)
	for _, fixture := range []struct{ file, source, ref string }{
		{"go/widget.go", "package widget\ntype Widget struct{}\n", "struct:widget.Widget"},
		{"mangle/widget.mg", "Decl widget(X).\n", "decl:widget/1"},
		{"python/widget.py", "class Widget:\n    pass\n", "py:python/widget.py:Widget"},
		{"bash/widget.bash", "prepare() { :; }\n", "bash/widget.bash:prepare"},
	} {
		t.Run(fixture.file, func(t *testing.T) {
			physical := writeWorkspaceFile(t, root, fixture.file, fixture.source)
			scope := NewFileScope(alias)
			var emitted []core.Fact
			scope.SetFactCallback(func(fact core.Fact) { emitted = append(emitted, fact) })
			require.NoError(t, scope.Open(physical))
			element := scope.GetElement(fixture.ref)
			require.NotNil(t, element)
			require.Equal(t, physical, element.File)
			for _, facts := range [][]core.Fact{emitted, scope.ScopeFacts()} {
				var evidence []string
				for _, fact := range facts {
					switch fact.Predicate {
					case "active_file", "file_in_scope":
						evidence = append(evidence, fact.Predicate)
						require.Equal(t, fixture.file, fact.Args[0], fact.Predicate)
					case "code_element":
						evidence = append(evidence, fact.Predicate)
						require.Equal(t, fixture.ref, fact.Args[0], fact.Predicate)
						require.Equal(t, fixture.file, fact.Args[2], fact.Predicate)
					}
				}
				require.ElementsMatch(t, []string{"active_file", "file_in_scope", "code_element"}, evidence)
			}
		})
	}
}

func TestRegisteredParserRelativePathPreservesExternalAndVirtualNames(t *testing.T) {
	root := physicalFixturePath(t, t.TempDir())
	alias := filepath.Join(t.TempDir(), "workspace")
	makeRegisteredScopeAlias(t, root, alias)
	factory := DefaultParserFactory(alias)
	const source = "class Widget:\n    pass\n"
	physical := writeWorkspaceFile(t, root, "app/widget.py", source)
	plain := writeWorkspaceFile(t, root, "app/plain.txt", source)
	insideAlias := filepath.Join(alias, "app", "alias.py")
	makeRegisteredScopeAlias(t, plain, insideAlias)
	outside := writeWorkspaceFile(t, t.TempDir(), "outside.py", source)
	outsideAlias := filepath.Join(t.TempDir(), "outside.py")
	makeRegisteredScopeAlias(t, outside, outsideAlias)
	outsideToInside := filepath.Join(t.TempDir(), "physical.py")
	makeRegisteredScopeAlias(t, physical, outsideToInside)
	virtualPhysical := filepath.Join(root, "missing.py")

	// Outside files and unresolved virtual names keep the legacy filepath.Rel
	// contract. Only a real in-workspace match gets a new label.
	for _, candidate := range []struct {
		name, path, want string
	}{
		{"physical", physical, "app/widget.py"},
		{"file_alias", insideAlias, "app/alias.py"},
		{"outside", outside, legacyRelativeFixturePath(t, alias, outside)},
		{"outside_alias", outsideAlias, legacyRelativeFixturePath(t, alias, outsideAlias)},
		{"outside_to_inside", outsideToInside, "app/widget.py"},
		{"virtual_physical", virtualPhysical, legacyRelativeFixturePath(t, alias, virtualPhysical)},
		{"relative_virtual", "." + string(filepath.Separator) + "virtual.py", "." + string(filepath.Separator) + "virtual.py"},
	} {
		t.Run(candidate.name, func(t *testing.T) {
			require.Equal(t, candidate.want, factory.RelativePath(candidate.path))
			elements, err := factory.Parse(candidate.path, []byte(source))
			require.NoError(t, err)
			require.Len(t, elements, 1)
			require.Equal(t, "py:"+candidate.want+":Widget", elements[0].Ref)
			require.Equal(t, candidate.path, elements[0].File)
		})
	}
}

func makeRegisteredScopeAlias(t *testing.T, target, alias string) {
	t.Helper()
	if err := os.Symlink(target, alias); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("workspace symlink unavailable: %v", err)
		}
		t.Fatal(err)
	}
}

func legacyRelativeFixturePath(t *testing.T, root, path string) string {
	t.Helper()
	rel, err := filepath.Rel(root, path)
	require.NoError(t, err)
	return filepath.ToSlash(rel)
}
