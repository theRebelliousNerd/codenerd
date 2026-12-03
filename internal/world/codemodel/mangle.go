package codemodel

import (
	"fmt"
	"strings"

	"codenerd/internal/mangle"
)

// MangleStatement is one statement of a Mangle source file: a Decl, a rule,
// a fact or a query, terminated by its top-level '.'.
type MangleStatement struct {
	Text               string
	StartLine, EndLine int
	// Start and End are byte offsets [Start, End) of Text in the source the
	// statement was split from.
	Start, End int
}

// SplitMangleStatements splits Mangle source into statements. It is a text
// splitter, not the Mangle parser: it has to keep working on a file the
// parser rejects, which is exactly the file somebody needs to repair.
func SplitMangleStatements(content string) []MangleStatement {
	var out []MangleStatement
	var lex mangleLexState
	var depth mangleDepth
	line, start, startLine := 1, -1, 1
	directive := false

	for i := 0; i < len(content); i++ {
		b := content[i]
		if b == '\n' {
			line++
		}
		if start < 0 && !lex.comment && !isMangleWhitespace(b) && b != '#' {
			start, startLine = i, line
			directive = mangleKeyword(content[i:], "Package") || mangleKeyword(content[i:], "Use")
		}
		if lex.hidden(b) || start < 0 {
			continue
		}
		// NAME and CONSTANT can contain dots. Scan each token only once,
		// so a long chain of qualified segments remains linear.
		if end := mangleWordEnd(content, i); end > i {
			i = end - 1
			continue
		}
		depth.scan(b)
		if !depth.top() {
			continue
		}
		if directive && b == '!' {
			// Package and Use introduce the file but are not fact spans.
			start = -1
			continue
		}
		if b != '.' || (i+1 < len(content) && (isMangleDigit(content[i+1]) || mangleUpper(content[i+1]))) {
			continue
		}
		end := i + 1
		out = append(out, MangleStatement{Text: content[start:end], StartLine: startLine, EndLine: line, Start: start, End: end})
		start = -1
	}
	return out
}

// mangleLexState identifies bytes in the lexer grammar's STRING, BYTESTRING
// or COMMENT. A byte string's b prefix does not change its quote handling.
type mangleLexState struct {
	quote           byte
	escape, comment bool
}

func (s *mangleLexState) hidden(b byte) bool {
	if s.comment {
		if b == '\n' {
			s.comment = false
		}
		return true
	}
	if s.quote != 0 {
		switch {
		case s.escape:
			s.escape = false
		case b == '\\':
			s.escape = true
		case b == s.quote:
			s.quote = 0
		}
		return true
	}
	switch b {
	case '#':
		s.comment = true
	case '"', '\'', '`':
		s.quote = b
	default:
		return false
	}
	return true
}

type mangleDepth struct{ paren, bracket, brace int }

func (d *mangleDepth) scan(b byte) {
	switch b {
	case '(':
		d.paren++
	case ')':
		d.paren = max(d.paren-1, 0)
	case '[':
		d.bracket++
	case ']':
		d.bracket = max(d.bracket-1, 0)
	case '{':
		d.brace++
	case '}':
		d.brace = max(d.brace-1, 0)
	}
}

func (d mangleDepth) top() bool { return d == (mangleDepth{}) }

func isMangleWhitespace(b byte) bool {
	switch b {
	case ' ', '\t', '\n', '\r', '\f':
		return true
	}
	return false
}

func mangleKeyword(s, key string) bool {
	return strings.HasPrefix(s, key) && (len(s) == len(key) || isMangleWhitespace(s[len(key)]) || s[len(key)] == '#')
}

func skipMangleTrivia(s string, i int) int {
	for i < len(s) {
		if isMangleWhitespace(s[i]) {
			i++
			continue
		}
		if s[i] == '#' {
			if end := strings.IndexByte(s[i:], '\n'); end >= 0 {
				i += end + 1
				continue
			}
			return len(s)
		}
		break
	}
	return i
}

func isMangleDigit(b byte) bool { return b >= '0' && b <= '9' }
func mangleUpper(b byte) bool   { return b >= 'A' && b <= 'Z' }
func mangleLower(b byte) bool   { return b >= 'a' && b <= 'z' }

func mangleWordEnd(s string, start int) int {
	i := start
	if s[i] == '/' {
		// CONSTANT permits dots even at the end of a slash-separated part.
		for i++; i < len(s); i++ {
			b := s[i]
			if !isMangleIdentByte(b) && b != '.' && b != '-' && b != '~' && b != '%' && b != '/' {
				break
			}
		}
		return i
	}
	if s[i] == ':' && i+1 < len(s) && mangleLower(s[i+1]) {
		i++
	}
	if !mangleLower(s[i]) {
		return start
	}
	for i++; i < len(s); i++ {
		if mangleNameChar(s[i]) {
			continue
		}
		if s[i] != '.' || i+1 == len(s) || !mangleNameChar(s[i+1]) {
			break
		}
	}
	return i
}

func mangleNameChar(b byte) bool { return isMangleIdentByte(b) || b == ':' }

// MangleHead returns a statement's head (the text before a top-level ":-")
// and whether the statement is a rule.
func MangleHead(statement string) (head string, isRule bool) {
	stmt := strings.TrimSpace(statement)
	if before, ok := strings.CutSuffix(stmt, "."); ok {
		stmt = strings.TrimSpace(before)
	}
	var lex mangleLexState
	var depth mangleDepth
	for i := 0; i < len(stmt); i++ {
		b := stmt[i]
		if lex.hidden(b) {
			continue
		}
		depth.scan(b)
		if depth.top() && (strings.HasPrefix(stmt[i:], ":-") || strings.HasPrefix(stmt[i:], "⟸")) {
			return strings.TrimSpace(stmt[:i]), true
		}
	}
	return strings.TrimSpace(stmt), false
}

// ManglePredicate returns the predicate name and arity a statement head
// names; "" when the head names none.
func ManglePredicate(head string) (pred string, arity int) {
	h := strings.TrimSpace(head)
	if h == "" {
		return "", 0
	}
	if after, ok := strings.CutPrefix(h, "?"); ok {
		h = after[skipMangleTrivia(after, 0):]
	}
	if mangleKeyword(h, "Decl") {
		h = h[skipMangleTrivia(h, len("Decl")):]
	}
	nameEnd := 0
	for nameEnd < len(h) && h[nameEnd] != '(' && h[nameEnd] != '#' && !isMangleWhitespace(h[nameEnd]) {
		nameEnd++
	}
	pred = strings.TrimSpace(h[:nameEnd])
	rest := h[skipMangleTrivia(h, nameEnd):]
	if pred == "" {
		return "", 0
	}
	if !strings.HasPrefix(rest, "(") {
		return pred, 0
	}
	return pred, mangleArity(mangleArgs(rest))
}

func mangleArgs(rest string) string {
	var lex mangleLexState
	depth := 0
	for i := 0; i < len(rest); i++ {
		b := rest[i]
		if lex.hidden(b) {
			continue
		}
		switch b {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return strings.TrimSpace(rest[1:i])
			}
		}
	}
	return ""
}

func mangleArity(args string) int {
	if args == "" {
		return 0
	}
	arity := 0
	nextArg := true
	angle, paren, bracket, brace := 0, 0, 0, 0
	var lex mangleLexState
	for i := 0; i < len(args); i++ {
		b := args[i]
		if nextArg && !lex.comment && lex.quote == 0 && b != '#' && b != ',' && !isMangleWhitespace(b) {
			arity++
			nextArg = false
		}
		if lex.hidden(b) {
			continue
		}
		switch b {
		case '<':
			angle++
		case '>':
			if angle > 0 {
				angle--
			}
		case '(':
			paren++
		case ')':
			if paren > 0 {
				paren--
			}
		case '[':
			bracket++
		case ']':
			if bracket > 0 {
				bracket--
			}
		case '{':
			brace++
		case '}':
			if brace > 0 {
				brace--
			}
		case ',':
			if angle == 0 && paren == 0 && bracket == 0 && brace == 0 {
				nextArg = true
			}
		}
	}
	return arity
}

// MangleBodyPredicates returns the predicates a rule's body reads, in order,
// each once. Built-in function calls (fn:..., :string:...) are not
// predicates and are left out.
func MangleBodyPredicates(statement string) []string {
	head, rule := MangleHead(statement)
	if !rule {
		return nil
	}
	body := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(statement), head))
	if after, ok := strings.CutPrefix(body, ":-"); ok {
		body = after
	} else {
		body = strings.TrimPrefix(body, "⟸")
	}
	seen := make(map[string]bool)
	var out []string
	var lex mangleLexState
	for i := 0; i < len(body); i++ {
		if lex.hidden(body[i]) {
			continue
		}
		end := mangleWordEnd(body, i)
		if end == i {
			continue
		}
		name := body[i:end]
		i = end - 1
		end = skipMangleTrivia(body, end)
		if end == len(body) || body[end] != '(' || !mangleLower(name[0]) || strings.Contains(name, ":") || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out
}

func isMangleIdentByte(b byte) bool {
	return b == '_' || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

// ParseMangle builds the element model of a Mangle source file. Statements are
// keyed by kind, predicate and a hash of their own text, never by ordinal: an
// ordinal renumbers every statement below an insertion, so a key the model was
// shown would silently name a different rule after the next edit.
func ParseMangle(path, src string) *File {
	src = Normalize(src)
	f := &File{Path: path, Language: LangMangle, Source: src}
	if _, err := mangle.ParseUnit(strings.NewReader(src)); err != nil {
		f.Err = err
		f.Errors = append(f.Errors, SyntaxError{Line: 1, Column: 1, Msg: err.Error()})
	} else {
		f.Parsed = true
	}

	var elements []Element
	for _, st := range SplitMangleStatements(src) {
		head, isRule := MangleHead(st.Text)
		pred, arity := ManglePredicate(head)
		if pred == "" {
			continue
		}
		kind := KindFact
		trimmedHead := strings.TrimSpace(head)
		switch {
		case strings.HasPrefix(trimmedHead, "Decl"):
			kind = KindDecl
		case strings.HasPrefix(trimmedHead, "?"):
			kind = KindQuery
		case isRule:
			kind = KindRule
		}
		e := Element{
			Name: pred, Names: []string{pred}, Kind: kind,
			Start: mangleDocStart(src, st.Start), End: st.End,
			DeclLine: st.StartLine, Exported: true,
		}
		e.UnitStart, e.UnitEnd = e.Start, e.End
		e.Signature, _, _ = strings.Cut(strings.TrimSpace(st.Text), "\n")
		e.Doc = mangleDocLine(src[e.Start:st.Start])
		e.StartLine = f.LineOf(e.Start)
		e.EndLine = f.LineOf(max(e.End-1, e.Start))
		e.Revision = Revision(src[e.Start:e.End])
		base := fmt.Sprintf("%s:%s/%d", kind, pred, arity)
		if kind != KindDecl {
			base += "@" + Revision(st.Text)[:6]
		}
		e.Key = base
		elements = append(elements, e)
	}
	assignKeys(elements, func(e *Element) string { return e.Key })
	f.Elements = elements
	return f
}

// mangleDocStart walks back from a statement over the comment lines directly
// above it (no blank line between) and returns where they begin.
func mangleDocStart(src string, stmtStart int) int {
	lineStart := strings.LastIndexByte(src[:stmtStart], '\n') + 1
	start := stmtStart
	if strings.TrimSpace(src[lineStart:stmtStart]) != "" {
		return start
	}
	start = lineStart
	for start > 0 {
		prevEnd := start - 1
		prevStart := strings.LastIndexByte(src[:prevEnd], '\n') + 1
		line := strings.TrimSpace(src[prevStart:prevEnd])
		if !strings.HasPrefix(line, "#") {
			break
		}
		start = prevStart
	}
	return start
}

func mangleDocLine(doc string) string {
	for line := range strings.SplitSeq(doc, "\n") {
		line = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "#"))
		if line != "" {
			return line
		}
	}
	return ""
}
