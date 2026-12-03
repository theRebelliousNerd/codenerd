package mangle

import (
	"context"

	"codeberg.org/TauCeti/mangle-go/parse/gen"
	"github.com/antlr4-go/antlr/v4"
)

type sourceToken struct {
	kind       int
	start, end int // Rune indices in the original source.
	line       int // One-based.
	column     int // Zero-based UTF-16 column.
}

func (t sourceToken) isPeriod(source []rune) bool {
	return t.end-t.start == 1 && source[t.start] == '.'
}

// The official lexer owns comments, literals, qualified names and numeric
// tokens. Guard its shared DFA state with the same lock as ParseUnit.
func lexSourceTokens(content string, source []rune) []sourceToken {
	_ = parseMu.Acquire(context.Background(), 1)
	defer parseMu.Release(1)

	lexer := gen.NewMangleLexer(antlr.NewInputStream(content))
	lexer.RemoveErrorListeners()
	// Reserve a bounded estimate to avoid repeatedly copying the token
	// slice on ordinary policy documents, including files with long literals.
	tokens := make([]sourceToken, 0, min(len(source)/2, 4096))
	var offset, column int
	for token := lexer.NextToken(); token.GetTokenType() != antlr.TokenEOF; token = lexer.NextToken() {
		if token.GetChannel() != antlr.TokenDefaultChannel {
			continue
		}
		start := token.GetStart()
		for _, r := range source[offset:start] {
			switch {
			case r == '\n':
				column = 0
			case r > 0xffff:
				column += 2
			default:
				column++
			}
		}
		offset = start
		tokens = append(tokens, sourceToken{
			kind: token.GetTokenType(), start: start, end: token.GetStop() + 1,
			line: token.GetLine(), column: column,
		})
	}
	return tokens
}
