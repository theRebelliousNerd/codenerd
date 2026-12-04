package specs

import (
	"slices"
	"testing"
)

func TestCodeLexerUsesCanonicalCompleteDeclarationPaths(t *testing.T) {
	if hits := CodeLexer(nil).Paths("See /src/a.go."); len(hits) != 0 {
		t.Fatalf("a lexer with no workspace roots accepted %v", hits)
	}
	lexer := CodeLexer([]string{"src", "native.code"})
	lines := []struct {
		text string
		want []string
	}{
		{"See `src/code.kts:Message`, `src/module.sub.R:Message`, `src/run.PSM1:Message`.", []string{"src/code.kts", "src/module.sub.R", "src/run.PSM1"}},
		{"See ./native.code/a.C++, /src/a.H, src/a.C and src/a.cpp.", []string{"native.code/a.C++", "src/a.H", "src/a.C", "src/a.cpp"}},
		{"See src/a.kt.bak, src/a.kt..bak, src/a.go.._bak, src/a.C++..bak and src/a.ps1-backup.", nil},
		{"See src/a.go... and src/a.kt.", []string{"src/a.go", "src/a.kt"}},
		{"See https://example.test/src/a.kt, other/src/a.kt, SRC/a.kt, ../src/a.kt, src/../x.kt, src//x.kt and src/a.md.", nil},
	}
	for _, line := range lines {
		var got []string
		for _, hit := range lexer.Paths(line.text) {
			got = append(got, hit.Rel)
		}
		if !slices.Equal(got, line.want) {
			t.Errorf("%q: got %v, want %v", line.text, got, line.want)
		}
	}
}
