package codemodel

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"unicode"

	sitter "github.com/smacker/go-tree-sitter"
	"github.com/smacker/go-tree-sitter/sql"
)

const maxSQLDiagnostics = 64

// parseSQL catalogs source declarations. Owner, name and statement offsets
// address the same LF-normalized source as every other CodeDOM model. The
// grammar preserves authored whitespace and quoting within those lines.
func parseSQL(path, source string, structure bool) *File {
	file := newFile(path, LangSQL, Normalize(source))
	file.Parsed = true
	if structure {
		file.sqlSource = newSQLFingerprintSource(source, file.Source)
	}
	parser := sitter.NewParser()
	defer parser.Close()
	parser.SetLanguage(sql.GetLanguage())
	bytes := sqlProjectionSource(source, file.Source)
	tree, err := parser.ParseCtx(context.Background(), nil, bytes)
	if err != nil || tree == nil {
		sqlDiagnostic(file, 1, 1, "SQL grammar could not parse input")
		return file
	}
	defer tree.Close()

	scan := compiledScan{file: file, source: bytes, declarationEnds: make(map[uint32]uint32, 1)}
	root := tree.RootNode()
	var statement, invalid *sitter.Node
	for i := 0; i < int(root.ChildCount()); i++ {
		node := root.Child(i)
		switch node.Type() {
		case ";":
			scan.sqlStatement(statement, invalid, node.EndByte())
			statement, invalid = nil, nil
		case "comment", "marginalia":
			// Comments before a statement do not belong to its span.
		default:
			// Separate grammar recovery fragments may follow an otherwise
			// intact CREATE node. Refuse the whole statement in that case.
			if statement == nil {
				statement = node
			} else if invalid == nil {
				invalid = node
			}
		}
	}
	scan.sqlStatement(statement, invalid, 0)
	numberSQLDuplicates(file)
	if file.sqlSource != nil {
		file.sqlSource.collectTokens(file.Parsed)
	}
	return file
}

func (s *compiledScan) sqlStatement(statement, invalid *sitter.Node, end uint32) {
	if statement == nil {
		return
	}
	if statement.HasError() {
		invalid = statement
	}
	if invalid != nil {
		for invalid.HasError() && !invalid.IsError() && !invalid.IsMissing() {
			child := sqlErrorChild(invalid)
			if child == nil {
				break
			}
			invalid = child
		}
		sqlNodeDiagnostic(s.file, invalid, "unrecognized or unsupported SQL syntax")
		return
	}
	if statement.Type() != "statement" || statement.NamedChildCount() != 1 {
		s.sqlKeepLayout(statement)
		return
	}
	node := statement.NamedChild(0)
	var decl compiledDecl
	var owner string
	relation := sqlDirectChild(node, "object_reference")
	switch node.Type() {
	case "create_table":
		decl.name, owner = sqlObjectName(relation, s.source)
		decl.kind, decl.body = KindSQLTable, sqlDirectChild(node, "column_definitions")
	case "create_view":
		decl.name, owner = sqlObjectName(relation, s.source)
		decl.kind, decl.body = KindSQLView, sqlDirectChild(node, "create_query")
	case "create_index":
		// The pinned grammar labels the index's optional name "column".
		// The table/indexed columns live in separate grammar subtrees.
		name, schema := sqlObjectName(relation, s.source)
		if sqlIdentifier(name, s.source) {
			owner = compiledOwner(schema, name.Content(s.source))
			decl.name = node.ChildByFieldName("column")
		}
		decl.kind, decl.body = KindSQLIndex, sqlDirectChild(node, "index_fields")
	default:
		s.sqlKeepLayout(statement)
		if sqlDirectChild(node, "keyword_create") != nil {
			sqlNodeDiagnostic(s.file, node, "SQL CREATE form is outside the supported declaration subset")
		}
		return
	}
	if !sqlIdentifier(decl.name, s.source) || decl.body == nil {
		sqlNodeDiagnostic(s.file, node, "SQL declaration form is outside the supported named subset")
		return
	}
	if s.file.sqlSource != nil {
		switch decl.kind {
		case KindSQLView:
			if sqlHasImplicitResult(node) {
				s.sqlKeepLayout(statement)
			}
		case KindSQLTable:
			s.sqlKeepColumnLayout(decl.body)
		}
	}
	name := decl.name.Content(s.source)
	s.declarationEnds[node.StartByte()] = end
	before := len(s.file.Elements)
	s.add(node, decl, name, compiledOwner(owner, name), owner)
	if len(s.file.Elements) > before {
		s.file.Elements[before].DeclLine = s.file.Elements[before].StartLine
	}
	delete(s.declarationEnds, node.StartByte())
}

func (s *compiledScan) sqlKeepLayout(node *sitter.Node) {
	if s.file.sqlSource != nil {
		s.file.sqlSource.keepLayout(int(node.StartByte()), int(node.EndByte()))
	}
}

// SQLite retains the authored type and default expression for table introspection.
func (s *compiledScan) sqlKeepColumnLayout(columns *sitter.Node) {
	for i := 0; i < int(columns.NamedChildCount()); i++ {
		column := columns.NamedChild(i)
		if column.Type() != "column_definition" {
			continue
		}
		if typ := column.ChildByFieldName("type"); typ != nil {
			s.sqlKeepLayout(typ)
		}
		for j := 0; j+1 < int(column.NamedChildCount()); j++ {
			if column.NamedChild(j).Type() != "keyword_default" {
				continue
			}
			for k := j + 1; k < int(column.NamedChildCount()); k++ {
				node := column.NamedChild(k)
				if node.Type() != "comment" && node.Type() != "marginalia" {
					s.sqlKeepLayout(node)
					break
				}
			}
			break
		}
	}
}

// SQLite derives some result column names from the authored expression.
func sqlHasImplicitResult(node *sitter.Node) bool {
	selectExpression := node.Type() == "select_expression"
	for i := 0; i < int(node.NamedChildCount()); i++ {
		child := node.NamedChild(i)
		if selectExpression && child.Type() == "term" && child.ChildByFieldName("alias") == nil {
			return true
		}
		if sqlHasImplicitResult(child) {
			return true
		}
	}
	return false
}

func sqlObjectName(ref *sitter.Node, source []byte) (*sitter.Node, string) {
	if ref == nil {
		return nil, ""
	}
	name := ref.ChildByFieldName("name")
	schema := ref.ChildByFieldName("schema")
	if schema == nil {
		return name, ""
	}
	if !sqlIdentifier(schema, source) {
		return nil, ""
	}
	return name, schema.Content(source)
}

func sqlIdentifier(n *sitter.Node, source []byte) bool {
	if n == nil || n.IsMissing() || n.HasError() {
		return false
	}
	name := n.Content(source)
	if name == "" || strings.ContainsFunc(name, unicode.IsControl) {
		return false
	}
	// The grammar parses double-quoted index names as string literals.
	// Admit only SQL identifier quoting and never a single-quoted string.
	if n.Type() == "literal" || strings.HasPrefix(name, "\"") {
		return len(name) > 2 && name[0] == '"' && name[len(name)-1] == '"'
	}
	return n.Type() == "identifier"
}

func sqlDirectChild(n *sitter.Node, kind string) *sitter.Node {
	for i := 0; i < int(n.NamedChildCount()); i++ {
		if child := n.NamedChild(i); child.Type() == kind {
			return child
		}
	}
	return nil
}

func sqlErrorChild(n *sitter.Node) *sitter.Node {
	for i := 0; i < int(n.ChildCount()); i++ {
		if child := n.Child(i); child.HasError() || child.IsMissing() {
			return child
		}
	}
	return nil
}

// sqlProjectionSource keeps the display offsets while honoring SQLite's
// LF-only terminator for double-dash comments. Bare CR stays a line break in
// File.Source, and is whitespace inside the parser's matching comment.
func sqlProjectionSource(raw, normalized string) []byte {
	source := []byte(normalized)
	if raw == normalized || !strings.Contains(raw, "--") || strings.Count(raw, "\r") == len(raw)-len(normalized) {
		return source
	}
	removed := 0
	for start := 0; start < len(raw); {
		text := raw[start:]
		size, _ := sqlToken(text)
		if size == 0 {
			c := text[0]
			if c == '"' || c == '\'' || c == '`' || c == '[' {
				break // Unterminated delimited token consumes the rest of the input.
			}
			size = 1
		}
		lineComment := strings.HasPrefix(text, "--")
		token := text[:size]
		for offset := 0; offset < len(token); {
			cr := strings.IndexByte(token[offset:], '\r')
			if cr < 0 {
				break
			}
			offset += cr
			rawOffset := start + offset
			if rawOffset+1 < len(raw) && raw[rawOffset+1] == '\n' {
				removed++
			} else if lineComment {
				source[rawOffset-removed] = ' '
			}
			offset++
		}
		start += size
	}
	return source
}

func sqlNodeDiagnostic(file *File, node *sitter.Node, message string) {
	offset := int(node.StartByte())
	line := file.LineOf(offset)
	sqlDiagnostic(file, line, offset-file.LineStart(line)+1, message)
}

func sqlDiagnostic(file *File, line, column int, message string) {
	file.Parsed = false
	if file.Err == nil {
		file.Err = fmt.Errorf("SQL syntax at %d:%d: %s", line, column, message)
	}
	if len(file.Errors) < maxSQLDiagnostics {
		file.Errors = append(file.Errors, SyntaxError{Line: line, Column: column, Msg: message})
	}
}

func numberSQLDuplicates(file *File) {
	counts := make(map[string]int)
	for _, element := range file.Elements {
		counts[element.Key]++
	}
	ordinal := make(map[string]int)
	for i := range file.Elements {
		element := &file.Elements[i]
		if counts[element.Key] > 1 {
			ordinal[element.Key]++
			element.Key += "#" + strconv.Itoa(ordinal[element.Key])
		}
	}
}
