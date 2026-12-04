package codemodel

import (
	"errors"
	"fmt"
	"sort"
	"strconv"
	"unicode/utf8"

	"github.com/vektah/gqlparser/v2/ast"
	"github.com/vektah/gqlparser/v2/gqlerror"
	"github.com/vektah/gqlparser/v2/lexer"
	"github.com/vektah/gqlparser/v2/parser"
)

const LangGraphQL = "graphql"

const (
	maxGraphQLSourceBytes = 1 << 20
	maxGraphQLTokens      = 50000
)

// gqlparser uses separate parsers for SDL and executable documents. Only
// complete SDL syntax supplies declarations. The executable parser accepts
// standalone operation/fragment documents, which supply no schema evidence.
func parseGraphQL(path, raw string, structure bool) *File {
	if len(raw) > maxGraphQLSourceBytes {
		f := newFile(path, LangGraphQL, "")
		return graphqlFailure(f, fmt.Errorf("GraphQL exceeds the %d-byte evidence limit", maxGraphQLSourceBytes))
	}
	f := newFile(path, LangGraphQL, Normalize(raw))
	if structure && raw != f.Source {
		f.compiledSource = newCompiledFingerprintSource(raw)
	}
	if !utf8.ValidString(f.Source) {
		return graphqlFailure(f, errors.New("GraphQL source must contain valid UTF-8"))
	}

	source := &ast.Source{Name: path, Input: f.Source}
	doc, schemaErr := parser.ParseSchemaWithLimit(source, maxGraphQLTokens)
	if schemaErr != nil {
		query, queryErr := parser.ParseQueryWithTokenLimit(source, maxGraphQLTokens)
		if queryErr == nil && len(query.Operations)+len(query.Fragments) > 0 {
			f.Parsed = true
			return f
		}
		return graphqlFailure(f, schemaErr)
	}
	roots, err := graphqlRoots(doc)
	if err != nil {
		return graphqlFailure(f, err)
	}

	lex := lexer.New(source)
	var tokens []lexer.Token
	for {
		token, err := lex.ReadToken()
		if err != nil {
			return graphqlFailure(f, err)
		}
		if token.Kind == lexer.EOF {
			break
		}
		if token.Kind == lexer.Dollar {
			return graphqlErrorAt(f, token.Pos, "variables are not allowed in SDL values")
		}
		if token.Kind != lexer.Comment {
			tokens = append(tokens, token)
		}
	}
	if err := projectGraphQLRoots(f, roots, tokens); err != nil {
		f.Elements = nil
		return graphqlFailure(f, err)
	}
	f.Parsed = true
	return f
}

type graphqlRoot struct {
	pos           *ast.Position
	keyword, name string
	prefixTokens  int
	extension     bool
}

func graphqlRoots(doc *ast.SchemaDocument) ([]graphqlRoot, error) {
	var roots []graphqlRoot
	for _, def := range doc.Definitions {
		roots = append(roots, graphqlRoot{pos: def.Position, keyword: graphqlKeyword(def.Kind), name: def.Name, prefixTokens: 1})
	}
	for _, def := range doc.Extensions {
		roots = append(roots, graphqlRoot{pos: def.Position, keyword: graphqlKeyword(def.Kind), name: def.Name, prefixTokens: 2, extension: true})
	}
	for _, def := range doc.Directives {
		if len(def.Directives) != 0 {
			return nil, gqlerror.ErrorLocf(def.Position.Src.Name, def.Position.Line, def.Position.Column, "directive definitions cannot carry directives")
		}
		roots = append(roots, graphqlRoot{pos: def.Position, keyword: "directive", name: def.Name, prefixTokens: 2})
	}
	for _, def := range doc.Schema {
		if len(def.OperationTypes) == 0 {
			return nil, gqlerror.ErrorLocf(def.Position.Src.Name, def.Position.Line, def.Position.Column, "schema definition requires an operation type")
		}
		roots = append(roots, graphqlRoot{pos: def.Position, keyword: "schema", prefixTokens: 1})
	}
	for _, def := range doc.SchemaExtension {
		roots = append(roots, graphqlRoot{pos: def.Position, keyword: "schema", prefixTokens: 2, extension: true})
	}
	if len(doc.DirectiveExtensions) != 0 {
		pos := doc.DirectiveExtensions[0].Position
		return nil, gqlerror.ErrorLocf(pos.Src.Name, pos.Line, pos.Column, "directive extensions are outside the supported GraphQL syntax")
	}
	if len(roots) == 0 {
		return nil, errors.New("empty GraphQL document")
	}
	sort.Slice(roots, func(i, j int) bool { return roots[i].pos.Start < roots[j].pos.Start })
	return roots, nil
}

func graphqlKeyword(kind ast.DefinitionKind) string {
	switch kind {
	case ast.Object:
		return "type"
	case ast.Interface:
		return "interface"
	case ast.InputObject:
		return "input"
	case ast.Enum:
		return "enum"
	case ast.Union:
		return "union"
	case ast.Scalar:
		return "scalar"
	default:
		return ""
	}
}

// The validated AST reports each declaration's name token (for schema roots,
// the token following "schema"). Its preceding keyword and possible
// description locate the start. The last non-comment token before the next
// validated root is the end. No delimiter or source-text heuristics are needed.
func projectGraphQLRoots(f *File, roots []graphqlRoot, tokens []lexer.Token) error {
	type rootRange struct{ start, keyword, anchor int }
	ranges := make([]rootRange, len(roots))
	for i, root := range roots {
		at := sort.Search(len(tokens), func(j int) bool { return tokens[j].Pos.Start >= root.pos.Start })
		prefix := at - root.prefixTokens
		if prefix < 0 || at == len(tokens) || tokens[at].Pos.Start != root.pos.Start {
			return errors.New("GraphQL parser did not provide a usable source location")
		}
		start := prefix
		if start > 0 && (tokens[start-1].Kind == lexer.String || tokens[start-1].Kind == lexer.BlockString) {
			if root.extension {
				pos := tokens[start-1].Pos
				return gqlerror.ErrorLocf(pos.Src.Name, pos.Line, pos.Column, "extensions cannot carry descriptions")
			}
			start--
		}
		ranges[i] = rootRange{start: start, keyword: prefix, anchor: at}
	}

	// gqlparser positions are rune offsets, and CodeDOM positions are byte
	// offsets. Most GraphQL source is ASCII and needs no conversion table.
	byteOffset := func(runeOffset int) int { return runeOffset }
	if runes := utf8.RuneCountInString(f.Source); runes != len(f.Source) {
		offsets := make([]int, 0, runes+1)
		for byteIndex := range f.Source {
			offsets = append(offsets, byteIndex)
		}
		offsets = append(offsets, len(f.Source))
		byteOffset = func(runeOffset int) int { return offsets[runeOffset] }
	}
	counts := make(map[string]int)
	for i, root := range roots {
		if root.name == "" {
			continue
		}
		r := ranges[i]
		next := len(tokens)
		if i+1 < len(ranges) {
			next = ranges[i+1].start
		}
		if next <= r.anchor {
			return errors.New("GraphQL parser reported overlapping declaration positions")
		}
		start, end := byteOffset(tokens[r.start].Pos.Start), byteOffset(tokens[next-1].Pos.End)
		name := tokens[r.anchor].Pos
		e := Element{
			Name: root.name, Key: root.name, Kind: Kind("graphql_" + root.keyword),
			Start: start, End: end, StartLine: f.LineOf(start), EndLine: f.LineOf(end - 1),
			DeclLine:  f.LineOf(byteOffset(tokens[r.keyword].Pos.Start)),
			NameStart: byteOffset(name.Start), NameEnd: byteOffset(name.End),
			Signature: root.keyword + " " + root.name, Revision: Revision(f.Source[start:end]),
		}
		if root.keyword == "directive" {
			e.Key = "directive." + e.Key
			e.Signature = "directive @" + root.name
		}
		if root.extension {
			e.Key = "extend." + e.Key
			e.Kind = Kind("graphql_extension")
			e.Signature = "extend " + e.Signature
		}
		counts[e.Key]++
		f.Elements = append(f.Elements, e)
	}

	ordinal := make(map[string]int)
	for i := range f.Elements {
		e := &f.Elements[i]
		if counts[e.Key] > 1 {
			ordinal[e.Key]++
			e.Key += "#" + strconv.Itoa(ordinal[e.Key])
		}
	}
	return nil
}

func graphqlErrorAt(f *File, pos ast.Position, message string) *File {
	return graphqlFailure(f, gqlerror.ErrorLocf(pos.Src.Name, pos.Line, pos.Column, "%s", message))
}

func graphqlFailure(f *File, err error) *File {
	f.Err = err
	diagnostic := SyntaxError{Line: 1, Column: 1, Msg: err.Error()}
	var gqlErr *gqlerror.Error
	if errors.As(err, &gqlErr) && len(gqlErr.Locations) > 0 {
		diagnostic.Line = gqlErr.Locations[0].Line
		diagnostic.Column = gqlErr.Locations[0].Column
		diagnostic.Msg = gqlErr.Message
	}
	f.Errors = []SyntaxError{diagnostic}
	return f
}
