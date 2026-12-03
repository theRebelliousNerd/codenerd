package world

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFileScopeLookupFollowsRegisteredIdentityAcrossRootSpellings(t *testing.T) {
	root := physicalFixturePath(t, t.TempDir())
	alias := filepath.Join(t.TempDir(), "workspace")
	makeRegisteredScopeAlias(t, root, alias)
	const file = "app/widget.py"
	const firstRef = "py:app/widget.py:First"
	const secondRef = "py:app/widget.py:Second"
	const firstSource = "class First:\n    pass\n"
	physical := writeWorkspaceFile(t, root, file, firstSource)
	aliased := filepath.Join(alias, filepath.FromSlash(file))
	extraAlias := filepath.Join(t.TempDir(), "widget.py")
	makeRegisteredScopeAlias(t, physical, extraAlias)
	unrelated := writeWorkspaceFile(t, t.TempDir(), "app/widget.py", firstSource)
	scope := NewFileScope(alias)
	require.NoError(t, scope.Open(physical))

	check := func(path, observed, ref string) {
		assert.True(t, scope.IsInScope(path), path)
		elements := scope.GetElementsByFile(path)
		if assert.Len(t, elements, 1, path) {
			assert.Equal(t, observed, elements[0].File)
			assert.Equal(t, ref, elements[0].Ref)
		}
		coreElements := scope.GetCoreElementsByFile(path)
		if assert.Len(t, coreElements, 1, path) {
			assert.Equal(t, observed, coreElements[0].File)
			assert.Equal(t, ref, coreElements[0].Ref)
		}
	}
	for _, path := range []string{physical, file, aliased, extraAlias} {
		check(path, physical, firstRef)
		ok, err := scope.VerifyFileHash(path)
		assert.NoError(t, err, path)
		assert.True(t, ok, path)
	}
	assert.False(t, scope.IsInScope(unrelated))
	assert.Empty(t, scope.GetCoreElementsByFile(unrelated))
	require.NoError(t, scope.Open(aliased))
	assert.Equal(t, []string{aliased}, scope.GetInScopeFiles())
	assert.Equal(t, aliased, scope.GetActiveFile())
	check(physical, aliased, firstRef)

	require.NoError(t, os.WriteFile(physical, []byte("class Second:\n    pass\n"), 0o644))
	ok, err := scope.VerifyFileHash(physical)
	assert.NoError(t, err)
	assert.False(t, ok)
	_, err = scope.ValidateElementRef(firstRef)
	assert.ErrorContains(t, err, "element stale")
	require.NoError(t, scope.Refresh())
	assert.Nil(t, scope.GetElement(firstRef))
	check(file, aliased, secondRef)
	ok, err = scope.VerifyFileHash(extraAlias)
	assert.NoError(t, err)
	assert.True(t, ok)

	require.NoError(t, os.Remove(physical))
	require.NoError(t, scope.Refresh())
	require.Empty(t, scope.GetElementsByFile(file))
	require.NoError(t, os.WriteFile(physical, []byte("class Second:\n    pass\n"), 0o644))
	ok, err = scope.VerifyFileHash(file)
	assert.ErrorContains(t, err, "file not in scope")
	assert.False(t, ok)
	require.NoError(t, scope.Refresh())
	check(physical, aliased, secondRef)

	scope.Close()
	assert.Empty(t, scope.ScopeFacts())
	assert.Empty(t, scope.GetInScopeFiles())
	assert.Empty(t, scope.GetActiveFile())
	for _, path := range []string{physical, file, aliased, extraAlias} {
		assert.False(t, scope.IsInScope(path), path)
		assert.Empty(t, scope.GetElementsByFile(path), path)
		assert.Empty(t, scope.GetCoreElementsByFile(path), path)
		ok, err := scope.VerifyFileHash(path)
		assert.Error(t, err)
		assert.False(t, ok)
	}
}

func TestFileScopeRefreshRekeysRetargetedExternalAlias(t *testing.T) {
	root := physicalFixturePath(t, t.TempDir())
	alias := filepath.Join(t.TempDir(), "workspace")
	makeRegisteredScopeAlias(t, root, alias)
	const first = "first/widget.py"
	const second = "second/widget.py"
	firstPath := writeWorkspaceFile(t, root, first, "class First:\n    pass\n")
	secondPath := writeWorkspaceFile(t, root, second, "class Second:\n    pass\n")
	observed := filepath.Join(t.TempDir(), "active.py")
	makeRegisteredScopeAlias(t, firstPath, observed)

	scope := NewFileScope(alias)
	require.NoError(t, scope.Open(observed))
	assert.True(t, scope.IsInScope(first))
	assert.False(t, scope.IsInScope(second))
	require.NoError(t, os.Remove(observed))
	makeRegisteredScopeAlias(t, secondPath, observed)
	assert.False(t, scope.IsInScope(first))
	assert.False(t, scope.IsInScope(second))

	require.NoError(t, scope.Refresh())
	assert.Equal(t, []string{observed}, scope.GetInScopeFiles())
	assert.Empty(t, scope.GetCoreElementsByFile(first))
	elements := scope.GetCoreElementsByFile(second)
	require.Len(t, elements, 1)
	assert.Equal(t, "py:second/widget.py:Second", elements[0].Ref)
	assert.Equal(t, observed, elements[0].File)
	ok, err := scope.VerifyFileHash(second)
	assert.NoError(t, err)
	assert.True(t, ok)
}

func TestFileScopePreservesDistinctInTreeAliasIdentities(t *testing.T) {
	root := physicalFixturePath(t, t.TempDir())
	alias := filepath.Join(t.TempDir(), "workspace")
	makeRegisteredScopeAlias(t, root, alias)
	source := writeWorkspaceFile(t, root, "app/widget.py", "class Widget:\n    pass\n")
	firstAlias := filepath.Join(root, "app", "first.py")
	secondAlias := filepath.Join(root, "app", "second.py")
	makeRegisteredScopeAlias(t, source, firstAlias)
	makeRegisteredScopeAlias(t, source, secondAlias)

	scope := NewFileScope(alias)
	require.NoError(t, scope.Open(source))
	require.Len(t, scope.GetInScopeFiles(), 3)
	for _, name := range []string{"app/widget.py", "app/first.py", "app/second.py"} {
		observed := filepath.Join(root, filepath.FromSlash(name))
		elements := scope.GetElementsByFile(observed)
		if assert.Len(t, elements, 1, observed) {
			assert.Equal(t, "py:"+name+":Widget", elements[0].Ref)
		}
		elements = scope.GetElementsByFile(name)
		if assert.Len(t, elements, 1, name) {
			assert.Equal(t, "py:"+name+":Widget", elements[0].Ref)
			assert.Equal(t, filepath.Join(root, filepath.FromSlash(name)), elements[0].File)
		}
	}

	// A lexical workspace name cannot label a different file after the
	// root alias is redirected. The loaded physical path still works.
	otherRoot := t.TempDir()
	writeWorkspaceFile(t, otherRoot, "app/widget.py", "class Unrelated:\n    pass\n")
	require.NoError(t, os.Remove(alias))
	makeRegisteredScopeAlias(t, otherRoot, alias)
	assert.False(t, scope.IsInScope("app/widget.py"))
	assert.Empty(t, scope.GetCoreElementsByFile("app/widget.py"))
	assert.True(t, scope.IsInScope(source))
}
