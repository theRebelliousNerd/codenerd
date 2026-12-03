package mangle

import (
	"context"
	"strings"

	"codeberg.org/TauCeti/mangle-go/ast"
	"codeberg.org/TauCeti/mangle-go/parse"
	"codeberg.org/TauCeti/mangle-go/parse/gen"
	"codeberg.org/TauCeti/mangle-go/symbols"
	"github.com/antlr4-go/antlr/v4"
)

const lspNameArity = -1 // Name constants are independent of predicate arity.

type lspToken struct {
	kind, start, end int // Rune indices in the original document.
	line, column     int // One-based line and zero-based UTF-16 column.
}

type lspOccurrence struct {
	symbol string
	column int
	arity  int
}

func (d *Document) symbolAt(line, col int) (lspOccurrence, bool) {
	for _, occurrence := range d.symbols[line] {
		// Predicate and name-constant tokens use only ASCII.
		if occurrence.column <= col && col < occurrence.column+len(occurrence.symbol) {
			return occurrence, true
		}
	}
	return lspOccurrence{}, false
}

// The official lexer owns comments, literals, qualified names and numeric
// tokens. Guard its shared DFA state with the same lock as ParseUnit.
func lspTokens(content string, source []rune) []lspToken {
	_ = parseMu.Acquire(context.Background(), 1)
	defer parseMu.Release(1)

	lexer := gen.NewMangleLexer(antlr.NewInputStream(content))
	lexer.RemoveErrorListeners()
	// Reserve a bounded estimate to avoid repeatedly copying the token
	// slice on ordinary policy documents, including files with long literals.
	tokens := make([]lspToken, 0, min(len(source)/2, 4096))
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
		tokens = append(tokens, lspToken{
			kind: token.GetTokenType(), start: start, end: token.GetStop() + 1,
			line: token.GetLine(), column: column,
		})
	}
	return tokens
}

type lspSpan struct {
	start  int // Includes any lexically unrecognized input before the first token.
	tokens []lspToken
}

func (s *LSPServer) indexDocumentLocked(doc *Document) {
	path := uriToPath(doc.URI)
	source := []rune(doc.Content)
	tokens := lspTokens(doc.Content, source)
	var spans []lspSpan
	declCount := 0
	begin, offset := 0, 0
	for i, tok := range tokens {
		directive := tokens[begin].kind == gen.MangleLexerPACKAGE || tokens[begin].kind == gen.MangleLexerUSE
		// Lexed punctuation is distinct from qualified names and literals.
		if directive && tok.kind != gen.MangleLexerBANG || !directive && (tok.end-tok.start != 1 || source[tok.start] != '.') {
			continue
		}
		if !directive {
			spans = append(spans, lspSpan{start: offset, tokens: tokens[begin : i+1]})
			if tokens[begin].kind == gen.MangleLexerDECL {
				declCount++
			}
		}
		begin, offset = i+1, tok.end
	}

	// The normal path pays for one grammar parse. When an edit leaves only
	// a broken suffix, the terminated prefix can still be parsed together.
	unit, err := ParseUnit(strings.NewReader(doc.Content))
	defer s.runDiagnosticsLocked(doc.URI, doc.Content, err)
	if err != nil && offset > 0 && offset < len(source) {
		unit, err = ParseUnit(strings.NewReader(string(source[:offset])))
	}
	if err == nil {
		decls := lspStatementDecls(unit)
		if len(decls) == declCount && len(unit.Clauses) == len(spans)-declCount {
			for _, span := range spans {
				if span.tokens[0].kind == gen.MangleLexerDECL {
					s.indexLSPStatement(doc, path, source, span.tokens, &decls[0], nil)
					decls = decls[1:]
				} else {
					s.indexLSPStatement(doc, path, source, span.tokens, nil, &unit.Clauses[0])
					unit.Clauses = unit.Clauses[1:]
				}
			}
			return
		}
	}
	// Recover valid complete statements around an invalid interior span.
	// Passing the original slice also preserves invalid leading characters
	// that the lexer recovered past rather than accepting a trimmed fragment.
	for _, span := range spans {
		end := span.tokens[len(span.tokens)-1].end
		unit, err := ParseUnit(strings.NewReader(string(source[span.start:end])))
		if err != nil {
			continue
		}
		switch {
		case span.tokens[0].kind == gen.MangleLexerDECL && len(unit.Decls) == 2 && len(unit.Clauses) == 0:
			s.indexLSPStatement(doc, path, source, span.tokens, &unit.Decls[1], nil)
		case len(unit.Decls) == 1 && len(unit.Clauses) == 1:
			s.indexLSPStatement(doc, path, source, span.tokens, nil, &unit.Clauses[0])
		}
	}
}

func lspStatementDecls(unit parse.SourceUnit) []ast.Decl {
	decls := unit.Decls
	for len(decls) != 0 {
		switch decls[0].DeclaredAtom.Predicate {
		case symbols.Package, symbols.Use:
			decls = decls[1:]
		default:
			return decls
		}
	}
	return nil
}

func (s *LSPServer) indexLSPStatement(doc *Document, path string, source []rune, tokens []lspToken, decl *ast.Decl, clause *ast.Clause) {
	spelling := func(t lspToken) string { return string(source[t.start:t.end]) }
	remember := func(t lspToken, symbol string, arity int) {
		doc.symbols[t.line] = append(doc.symbols[t.line], lspOccurrence{symbol, t.column, arity})
	}
	reference := func(t lspToken, symbol string, arity int, kind ReferenceKind) {
		remember(t, symbol, arity)
		s.addReference(symbol, path, t.line, t.column, arity, kind)
	}

	if decl != nil {
		atom := decl.DeclaredAtom
		head := tokens[1]
		remember(head, atom.Predicate.Symbol, len(atom.Args))
		s.addDefinition(atom.Predicate.Symbol, path, head.line, head.column, SymbolPredicate, len(atom.Args), string(source[tokens[0].start:tokens[len(tokens)-1].end]))
	} else {
		head, name, arity := tokens[0], clause.Head.Predicate.Symbol, len(clause.Head.Args)
		if clause.Premises == nil {
			reference(head, name, arity, RefInFact)
		} else {
			s.addDefinition(name, path, head.line, head.column, SymbolRule, arity, "")
			reference(head, name, arity, RefInHead)
			body := make([]ast.Atom, 0, len(clause.Premises))
			for _, premise := range clause.Premises {
				switch p := premise.(type) {
				case ast.Atom:
					body = append(body, p)
				case ast.NegAtom:
					body = append(body, p.Atom)
				case ast.TemporalLiteral:
					if atom, ok := p.Literal.(ast.Atom); ok {
						body = append(body, atom)
					}
				}
			}
			// On an accepted clause every body NAME followed by '(' with
			// a matching predicate is a real literal. Function terms use
			// fn: names and cannot appear as those literals.
			inBody := false
			for i, tok := range tokens[:len(tokens)-1] {
				switch tok.kind {
				case gen.MangleLexerCOLONDASH, gen.MangleLexerLONGLEFTDOUBLEARROW:
					inBody = true
				case gen.MangleLexerPIPEGREATER:
					inBody = false
				case gen.MangleLexerNAME:
					if inBody && len(body) > 0 && tokens[i+1].kind == gen.MangleLexerLPAREN &&
						spelling(tok) == body[0].Predicate.Symbol {
						atom := body[0]
						reference(tok, atom.Predicate.Symbol, len(atom.Args), RefInBody)
						body = body[1:]
					}
				}
			}
		}
	}
	for _, tok := range tokens {
		if tok.kind == gen.MangleLexerCONSTANT {
			reference(tok, spelling(tok), lspNameArity, RefInFact)
		}
	}
}
