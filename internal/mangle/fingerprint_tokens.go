package mangle

import (
	"context"
	"unicode/utf8"

	"codeberg.org/TauCeti/mangle-go/parse/gen"
	"github.com/antlr4-go/antlr/v4"
)

// SourceTokenSpan locates a native lexical token in the original bytes.
type SourceTokenSpan struct{ Start, End int }

// SourceTokenSpans returns native non-whitespace tokens, including comments.
// It refuses input the lexer recovered past instead of dropping source bytes.
func SourceTokenSpans(text string) ([]SourceTokenSpan, bool) {
	if !utf8.ValidString(text) {
		return nil, false
	}
	ascii := len(text) == utf8.RuneCountInString(text)
	_ = parseMu.Acquire(context.Background(), 1)
	defer parseMu.Release(1)
	lexer := gen.NewMangleLexer(antlr.NewInputStream(text))
	lexer.RemoveErrorListeners()
	spans := make([]SourceTokenSpan, 0, min(len(text)/4, 4096))
	byteOffset, runeOffset := 0, 0
	for token := lexer.NextToken(); token.GetTokenType() != antlr.TokenEOF; token = lexer.NextToken() {
		if token.GetStart() != runeOffset {
			return nil, false
		}
		start := byteOffset
		length := token.GetStop() + 1 - runeOffset
		if ascii {
			byteOffset += length
		} else {
			for range length {
				_, width := utf8.DecodeRuneInString(text[byteOffset:])
				byteOffset += width
			}
		}
		runeOffset += length
		if token.GetTokenType() != gen.MangleLexerWHITESPACE {
			spans = append(spans, SourceTokenSpan{Start: start, End: byteOffset})
		}
	}
	return spans, byteOffset == len(text)
}
