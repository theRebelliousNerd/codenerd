package mangle

import (
	"context"
	"slices"
	"unicode/utf8"

	"codeberg.org/TauCeti/mangle-go/parse/gen"
	"github.com/antlr4-go/antlr/v4"
)

// SourceTokenSpan locates a native lexical token in the original bytes.
type SourceTokenSpan struct{ Start, End int }

// sourceSpanLexer uses the native lexer's virtual emission hook for the
// span-only reader. The reader consumes emitted bounds immediately and
// never stores an ANTLR token. EOF still comes from the native lexer.
type sourceSpanLexer struct {
	*gen.MangleLexer
	marker antlr.CommonToken
}

func (l *sourceSpanLexer) Emit() antlr.Token {
	l.EmitToken(&l.marker)
	return &l.marker
}

func (l *sourceSpanLexer) nextSpan() (kind, start, end int) {
	token := l.NextToken()
	if token == &l.marker {
		return l.GetType(), l.TokenStartCharIndex, l.GetCharIndex()
	}
	// Native EOF and any explicitly emitted token retain stock metadata.
	return token.GetTokenType(), token.GetStart(), token.GetStop() + 1
}

// SourceTokenSpans returns native non-whitespace tokens, including comments.
// It refuses input the lexer recovered past instead of dropping source bytes.
func SourceTokenSpans(text string) ([]SourceTokenSpan, bool) {
	ascii := true
	for i := 0; i < len(text); i++ {
		if text[i] >= utf8.RuneSelf {
			ascii = false
			break
		}
	}
	if !ascii && !utf8.ValidString(text) {
		return nil, false
	}
	_ = parseMu.Acquire(context.Background(), 1)
	defer parseMu.Release(1)
	lexer := &sourceSpanLexer{MangleLexer: gen.NewMangleLexer(antlr.NewInputStream(text))}
	lexer.RemoveErrorListeners()
	lexer.Virt = lexer
	const initialSpans = 4096
	spans := make([]SourceTokenSpan, 0, min(len(text)/4, initialSpans))
	byteOffset, runeOffset := 0, 0
	for kind, tokenStart, tokenEnd := lexer.nextSpan(); kind != antlr.TokenEOF; kind, tokenStart, tokenEnd = lexer.nextSpan() {
		if tokenStart != runeOffset {
			return nil, false
		}
		start := byteOffset
		length := tokenEnd - runeOffset
		if ascii {
			byteOffset += length
		} else {
			for range length {
				_, width := utf8.DecodeRuneInString(text[byteOffset:])
				byteOffset += width
			}
		}
		runeOffset += length
		if kind != gen.MangleLexerWHITESPACE {
			if len(spans) == initialSpans && len(spans) == cap(spans) {
				// Reserve ahead only after a substantial token count. The
				// cap keeps long literals or comments from driving memory
				// much beyond what the actual token stream needs.
				if target := min(len(text)/4, 1<<17); target > initialSpans {
					spans = slices.Grow(spans, target-initialSpans)
				}
			}
			spans = append(spans, SourceTokenSpan{Start: start, End: byteOffset})
		}
	}
	return spans, byteOffset == len(text)
}
