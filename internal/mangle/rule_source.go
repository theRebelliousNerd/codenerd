package mangle

import (
	"strings"

	"codeberg.org/TauCeti/mangle-go/parse/gen"
)

// ExtractRuleClause locates the first rule starting on its own line in source.
// The native lexer distinguishes clause terminators from decimal points,
// qualified names, comments and written literal contents. The extracted
// text still requires parsing and validation by the caller. The second
// result reports a lexical rule separator even if the rule head is unclear.
func ExtractRuleClause(source string) (string, bool) {
	runes := []rune(source)
	tokens := lexSourceTokens(source, runes)
	start, depth := -1, 0
	body, sawSeparator := false, false
	for i, token := range tokens {
		isSeparator := token.kind == gen.MangleLexerCOLONDASH || token.kind == gen.MangleLexerLONGLEFTDOUBLEARROW
		sawSeparator = sawSeparator || isSeparator
		if !body && depth == 0 && startsHeadLine(runes, tokens, i) {
			start = token.start
		}
		if start == -1 {
			continue
		}
		switch token.kind {
		case gen.MangleLexerLPAREN, gen.MangleLexerLBRACKET, gen.MangleLexerLBRACE:
			depth++
		case gen.MangleLexerRPAREN, gen.MangleLexerRBRACKET, gen.MangleLexerRBRACE:
			depth = max(0, depth-1)
		case gen.MangleLexerCOLONDASH, gen.MangleLexerLONGLEFTDOUBLEARROW:
			body = body || depth == 0
		}
		if depth == 0 && token.isPeriod(runes) {
			if body {
				return string(runes[start:token.end]), true
			}
			start = -1
		}
	}
	if body {
		// A missing terminator must still reach the parser for diagnostics.
		return strings.TrimSpace(string(runes[start:])), true
	}
	return "", sawSeparator
}

func startsHeadLine(source []rune, tokens []sourceToken, i int) bool {
	token := tokens[i]
	if token.kind != gen.MangleLexerNAME ||
		i+1 == len(tokens) || tokens[i+1].kind != gen.MangleLexerLPAREN ||
		i > 0 && tokens[i-1].line == token.line {
		return false
	}
	line := token.start
	for line > 0 && source[line-1] != '\n' {
		line--
	}
	prefix := strings.TrimSpace(string(source[line:token.start]))
	return prefix == "" || prefix == "-" || prefix == "*"
}
