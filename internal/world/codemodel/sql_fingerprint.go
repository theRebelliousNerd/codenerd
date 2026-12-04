package codemodel

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"io"
	"sort"
	"strings"
)

// SQLFingerprintV1Prefix identifies versioned SQL lexical source fingerprints.
const SQLFingerprintV1Prefix = "sql1:"

type sqlSpan struct{ start, end int }

type sqlFingerprintSource struct {
	raw    string
	crlf   []int
	opaque []sqlSpan // Sorted raw statement ranges whose layout is significant or unproven.
	tokens []sqlSpan
	lexed  bool
}

func newSQLFingerprintSource(raw string, normalized string) *sqlFingerprintSource {
	s := &sqlFingerprintSource{raw: raw}
	if len(raw) != len(normalized) {
		s.crlf = newCompiledFingerprintSource(raw).crlf
	}
	return s
}

func (s *sqlFingerprintSource) rawOffset(offset int) int {
	return offset + sort.SearchInts(s.crlf, offset)
}

func (s *sqlFingerprintSource) keepLayout(start, end int) {
	s.opaque = append(s.opaque, sqlSpan{s.rawOffset(start), s.rawOffset(end)})
}

func (s *sqlFingerprintSource) collectTokens(parsed bool) {
	if !parsed || strings.IndexByte(s.raw, 0) >= 0 {
		return
	}
	for start, region := 0, 0; start < len(s.raw); {
		if region < len(s.opaque) && start == s.opaque[region].start {
			span := s.opaque[region]
			s.tokens = append(s.tokens, span)
			start = span.end
			region++
			continue
		}
		size, layout := sqlToken(s.raw[start:])
		if size == 0 || region < len(s.opaque) && start+size > s.opaque[region].start {
			return
		}
		if !layout {
			s.tokens = append(s.tokens, sqlSpan{start, start + size})
		}
		start += size
	}
	s.lexed = true
}

func (f *File) sqlStructureFingerprint(e *Element) string {
	s := f.sqlSource
	if s == nil {
		text := f.Source
		if e != nil {
			text = f.Text(e)
		}
		return parseSQL("", text, true).sqlStructureFingerprint(nil)
	}
	if e == nil {
		return s.fingerprint(0, len(s.raw))
	}
	if e.Start < 0 || e.End < e.Start || e.End > len(f.Source) {
		return exactSQLFingerprint("")
	}
	return s.fingerprint(s.rawOffset(e.Start), s.rawOffset(e.End))
}

func (s *sqlFingerprintSource) fingerprint(start, end int) string {
	if !s.lexed {
		return exactSQLFingerprint(s.raw[start:end])
	}
	h := sha256.New()
	_, _ = h.Write([]byte{0})
	const chunkSize = 4096
	encoded := make([]byte, 0, min(end-start+1, chunkSize))
	first := sort.Search(len(s.tokens), func(i int) bool { return s.tokens[i].end > start })
	for _, token := range s.tokens[first:] {
		if token.start >= end {
			break
		}
		if token.start < start || token.end > end {
			return exactSQLFingerprint(s.raw[start:end])
		}
		length := token.end - token.start
		encoded = binary.AppendUvarint(encoded, uint64(length))
		if len(encoded)+length >= chunkSize {
			_, _ = h.Write(encoded)
			_, _ = io.WriteString(h, s.raw[token.start:token.end])
			encoded = encoded[:0]
		} else {
			encoded = append(encoded, s.raw[token.start:token.end]...)
		}
	}
	_, _ = h.Write(encoded)
	var sum [sha256.Size]byte
	return SQLFingerprintV1Prefix + hex.EncodeToString(h.Sum(sum[:0])[:8])
}

func exactSQLFingerprint(text string) string {
	h := sha256.New()
	_, _ = h.Write([]byte{1})
	_, _ = io.WriteString(h, text)
	var sum [sha256.Size]byte
	return SQLFingerprintV1Prefix + hex.EncodeToString(h.Sum(sum[:0])[:8])
}

// sqlToken recognizes SQLite token boundaries for the foldable DDL subset.
// Unknown or unterminated tokens stop layout folding for the input.
func sqlToken(text string) (size int, layout bool) {
	c := text[0]
	switch {
	case sqlSpace(c):
		i := 1
		for i < len(text) && sqlSpace(text[i]) {
			i++
		}
		return i, true
	case strings.HasPrefix(text, "--"):
		return sqlLineCommentSize(text), true
	case strings.HasPrefix(text, "/*"):
		if i := strings.Index(text[2:], "*/"); i >= 0 {
			return i + 4, true
		}
		if len(text) > 2 {
			return len(text), true
		}
		return 1, false
	case c == '"' || c == '\'' || c == '`':
		return sqlQuotedSize(text, c), false
	case c == '[':
		if i := strings.IndexByte(text[1:], ']'); i >= 0 {
			return i + 2, false
		}
		return 0, false
	case (c == 'x' || c == 'X') && len(text) > 1 && text[1] == '\'':
		if i := strings.IndexByte(text[2:], '\''); i >= 0 {
			return i + 3, false
		}
		return 0, false
	case c == '?':
		i := 1
		for i < len(text) && sqlDigit(text[i]) {
			i++
		}
		return i, false
	case c == ':' || c == '@' || c == '$' || c == '#':
		return sqlNamedParameterSize(text), false
	case sqlDigit(c) || c == '.' && len(text) > 1 && sqlDigit(text[1]):
		return sqlNumberSize(text), false
	case sqlIdent(c):
		return sqlIdentEnd(text, 1), false
	}
	for _, op := range [...]string{"->>", "->", "||", "<<", ">>", "<=", ">=", "==", "!=", "<>"} {
		if strings.HasPrefix(text, op) {
			return len(op), false
		}
	}
	if strings.ContainsRune("(),;+-*/%=<>|&~.", rune(c)) {
		return 1, false
	}
	return 0, false
}

func sqlLineCommentSize(text string) int {
	if end := strings.IndexByte(text, '\n'); end >= 0 {
		return end + 1
	}
	return len(text)
}

func sqlNamedParameterSize(text string) int {
	i := 1
	hasName := false
	for i < len(text) {
		switch {
		case sqlIdent(text[i]):
			hasName = true
			i++
		case strings.HasPrefix(text[i:], "::"):
			i += 2
		case hasName && text[i] == '(':
			i++
			for i < len(text) && text[i] != ')' && !sqlSpace(text[i]) {
				i++
			}
			if i < len(text) && text[i] == ')' {
				return i + 1
			}
			return i
		default:
			return i
		}
	}
	return i
}

func sqlQuotedSize(text string, delimiter byte) int {
	for i := 1; i < len(text); i++ {
		if text[i] == delimiter {
			if i+1 == len(text) || text[i+1] != delimiter {
				return i + 1
			}
			i++
		}
	}
	return 0
}

func sqlNumberSize(text string) int {
	if len(text) > 2 && text[0] == '0' && (text[1] == 'x' || text[1] == 'X') {
		return sqlIdentEnd(text, 2)
	}
	i := sqlDigitsEnd(text, 0)
	if i < len(text) && text[i] == '.' {
		i = sqlDigitsEnd(text, i+1)
	}
	if i+1 < len(text) && (text[i] == 'e' || text[i] == 'E') {
		j := i + 1
		if text[j] == '+' || text[j] == '-' {
			j++
		}
		if j < len(text) && sqlDigit(text[j]) {
			i = sqlDigitsEnd(text, j+1)
		}
	}
	return sqlIdentEnd(text, i)
}

func sqlDigitsEnd(text string, i int) int {
	for i < len(text) && (sqlDigit(text[i]) || text[i] == '_') {
		i++
	}
	return i
}

func sqlIdentEnd(text string, i int) int {
	for i < len(text) && sqlIdent(text[i]) {
		i++
	}
	return i
}

func sqlDigit(c byte) bool { return c >= '0' && c <= '9' }

func sqlSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f'
}

func sqlIdent(c byte) bool {
	return c >= 0x80 || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || sqlDigit(c) || c == '_' || c == '$'
}
