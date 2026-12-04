package mangle

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"codeberg.org/TauCeti/mangle-go/parse/gen"
	"github.com/antlr4-go/antlr/v4"
)

func TestSourceTokenSpansMatchStockNativeEmission(t *testing.T) {
	for _, text := range []string{
		"", " \t\r\n", "# native comment\r\nf( /name, 1.5 ).\r\n",
		"Declared(\u00a0).", "f( b\"bytes\", `雪\r😀`, 'a  b', \"two\\\"  spaces\").",
		"bad( \"unterminated\r\n", "f(1).@ g(2).", "f(1).\xFF", "f(1).@",
		strings.Repeat("qualified.input(/root, 17). # witness\r\n", 1600),
	} {
		got, gotOK := SourceTokenSpans(text)
		want, wantOK := stockSourceSpans(text)
		if gotOK != wantOK || !reflect.DeepEqual(got, want) {
			t.Fatalf("native token drift for %.90q: got %d tokens (%t), want %d (%t)", text, len(got), gotOK, len(want), wantOK)
		}
	}
}

func stockSourceSpans(text string) ([]SourceTokenSpan, bool) {
	if !utf8.ValidString(text) {
		return nil, false
	}
	offsets := make([]int, 0, utf8.RuneCountInString(text)+1)
	for i := range text {
		offsets = append(offsets, i)
	}
	offsets = append(offsets, len(text))

	_ = parseMu.Acquire(context.Background(), 1)
	defer parseMu.Release(1)
	lexer := gen.NewMangleLexer(antlr.NewInputStream(text))
	lexer.RemoveErrorListeners()
	out := []SourceTokenSpan{}
	cursor := 0
	for token := lexer.NextToken(); token.GetTokenType() != antlr.TokenEOF; token = lexer.NextToken() {
		if token.GetStart() != cursor {
			return nil, false
		}
		cursor = token.GetStop() + 1
		if token.GetTokenType() != gen.MangleLexerWHITESPACE {
			out = append(out, SourceTokenSpan{Start: offsets[token.GetStart()], End: offsets[cursor]})
		}
	}
	return out, offsets[cursor] == len(text)
}
