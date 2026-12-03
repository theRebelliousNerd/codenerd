package core

import (
	"crypto/sha256"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

const projectionFixture = `# orientation projection
Decl oriented_head(Head) bound [/string].
Decl oriented_document(Path, Digest) bound [/string, /string].
Decl orient_role_pending(Path, Rank) bound [/string, /number].
oriented_head("abc123").
oriented_document("Docs/a.md", "d1").
oriented_document("Docs/quote \"b\".md", "d2\\n").
orient_role_pending("Docs/a.md", 3).
orient_role_pending("Docs/c.md", -17).
`

func writeProjection(t *testing.T, workspace, text string) string {
	t.Helper()
	dir := filepath.Join(workspace, ".nerd", "orientation")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "orientation.mg")
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// A parse remembered across processes is that parse: the cache's answer for
// the same text equals the parser's, a changed text is parsed again, and an
// unreadable cache costs only the parse.
func TestParsedProjectionCacheAnswersAsTheParser(t *testing.T) {
	ws := t.TempDir()
	path := writeProjection(t, ws, projectionFixture)
	want, err := parseProjectionText(path, []byte(projectionFixture))
	if err != nil {
		t.Fatal(err)
	}
	parses := 0
	parse := func(text string) func() (parsedOrientationProjection, error) {
		return func() (parsedOrientationProjection, error) {
			parses++
			return parseProjectionText(path, []byte(text))
		}
	}
	cache := projectionCachePath(path)
	for i := 0; i < 2; i++ {
		actual, err := cachedProjectionParse(cache, sha256.Sum256([]byte(projectionFixture)), parse(projectionFixture))
		if err != nil {
			t.Fatal(err)
		}
		if actual.decls != want.decls || !reflect.DeepEqual(actual.facts, want.facts) {
			t.Fatalf("pass %d: cache answered %q %v, parser %q %v", i, actual.decls, actual.facts, want.decls, want.facts)
		}
	}
	if parses != 1 {
		t.Fatalf("the same text was parsed %d times, want once", parses)
	}
	if _, err := os.Stat(cache); err != nil {
		t.Fatalf("no cache at %s: %v", cache, err)
	}

	changed := projectionFixture + `oriented_document("Docs/new.md", "d3").` + "\n"
	actual, err := cachedProjectionParse(cache, sha256.Sum256([]byte(changed)), parse(changed))
	if err != nil {
		t.Fatal(err)
	}
	if parses != 2 || len(actual.facts) != len(want.facts)+1 {
		t.Fatalf("a changed text was not parsed again (parses %d, rows %d)", parses, len(actual.facts))
	}

	if err := os.WriteFile(cache, []byte("garbage"), 0o644); err != nil {
		t.Fatal(err)
	}
	if actual, err := cachedProjectionParse(cache, sha256.Sum256([]byte(changed)), parse(changed)); err != nil || len(actual.facts) != len(want.facts)+1 || parses != 3 {
		t.Fatalf("an unreadable cache: rows %d, parses %d, err %v", len(actual.facts), parses, err)
	}
}

// A kernel booting on the projection gets the same rows whether its process
// parsed the projection or read the remembered parse.
func TestKernelBootsTheSameRowsFromTheRememberedParse(t *testing.T) {
	ws := t.TempDir()
	path := writeProjection(t, ws, projectionFixture)
	parsed, err := parseProjectionText(path, []byte(projectionFixture))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cachedProjectionParse(projectionCachePath(path), sha256.Sum256([]byte(projectionFixture)), func() (parsedOrientationProjection, error) {
		return parseProjectionText(path, []byte(projectionFixture))
	}); err != nil {
		t.Fatal(err)
	}
	orientationProjectionCacheMu.Lock()
	delete(orientationProjectionCache, path) // a new process: nothing in memory
	orientationProjectionCacheMu.Unlock()
	k, err := NewRealKernelWithWorkspace(ws)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range parsed.facts {
		rows, err := k.Query(want.Predicate)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, r := range rows {
			if reflect.DeepEqual(r.Args, want.Args) {
				found = true
			}
		}
		if !found {
			t.Fatalf("booted kernel lacks %v (has %v)", want, rows)
		}
	}
}
