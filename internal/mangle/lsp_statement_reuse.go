package mangle

import (
	"slices"

	"codeberg.org/TauCeti/mangle-go/parse/gen"
)

// lspParsedStatement retains the navigation shape of one parser-accepted
// statement. No AST is kept alive by the editor index.
type lspParsedStatement struct {
	bounds lspStatementRange
	shape  lspStatementShape
}

type lspStatementRange struct {
	start, end  int
	declaration bool
}

func (span lspSpan) sourceRange() lspStatementRange {
	return lspStatementRange{
		start: span.start, end: span.tokens[len(span.tokens)-1].end,
		declaration: span.tokens[0].kind == gen.MangleLexerDECL,
	}
}

// reuseLSPStatements validates one changed statement with the official parser.
// The old document was accepted as a complete unit. The new lexer must still
// partition both surrounding regions into exactly the same statements, and
// those regions must be rune-for-rune identical, including directives and
// trailing input. A same-kind statement can therefore replace the old one
// without changing the document-level grammar or its diagnostics.
func reuseLSPStatements(prior *Document, source []rune, spans []lspSpan) []lspParsedStatement {
	if prior == nil || prior.parsed == nil {
		return nil
	}
	parsed := prior.parsed
	if len(parsed) != len(spans) {
		return nil
	}
	previous := []rune(prior.Content)
	changed := -1
	for i, span := range spans {
		old, current := parsed[i].bounds, span.sourceRange()
		if old.declaration != current.declaration {
			return nil
		}
		if slices.Equal(previous[old.start:old.end], source[current.start:current.end]) {
			continue
		}
		if changed != -1 {
			return nil
		}
		changed = i
	}
	if changed == -1 {
		return nil
	}
	old, current := parsed[changed].bounds, spans[changed].sourceRange()
	if !slices.Equal(previous[:old.start], source[:current.start]) ||
		!slices.Equal(previous[old.end:], source[current.end:]) {
		return nil
	}
	shape, ok := parseLSPStatement(source[current.start:current.end], spans[changed].tokens[0].kind)
	if !ok || (shape.kind == SymbolPredicate) != old.declaration {
		return nil
	}
	parsed[changed].shape = shape
	// Validation succeeded. Transfer the cache to the new document, which
	// uses a fresh token pass to derive every source location.
	for i, span := range spans {
		parsed[i].bounds = span.sourceRange()
	}
	return parsed
}
