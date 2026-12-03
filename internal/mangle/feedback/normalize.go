package feedback

import (
	"strconv"
	"strings"
)

// NormalizeRuleInput prepares a rule for parsing by fixing common escape issues
// in LLM output. It fixes:
// 1. Prolog-style negation (\+) to Mangle negation (!) outside strings
// 2. Backslashes inside quoted strings (unknown escapes get doubled so they
// parse as literal text instead of failing the lexer)
//
// Native single, double and long literals retain their delimiter and value.
// Byte strings admit all lowercase hexadecimal byte escapes.
func NormalizeRuleInput(rule string) string {
	rule = strings.TrimSpace(rule)

	// If the entire rule is a JSON-quoted string, unquote it first.
	if strings.HasPrefix(rule, "\"") && strings.HasSuffix(rule, "\"") {
		if unquoted, err := strconv.Unquote(rule); err == nil {
			rule = strings.TrimSpace(unquoted)
		}
	}

	if !strings.Contains(rule, "\\") {
		return rule
	}

	var sb strings.Builder
	sb.Grow(len(rule))

	var delimiter byte
	isBytes := false
	for i := 0; i < len(rule); i++ {
		c := rule[i]
		if delimiter != 0 {
			if c == '\\' {
				if delimiter == '"' {
					i = copyStringEscape(rule, i, &sb, isBytes)
				} else {
					// Keep the parser's original escape checks for single
					// and long literals.
					end := min(i+2, len(rule))
					sb.WriteString(rule[i:end])
					i = end - 1
				}
				continue
			}
			if c == delimiter {
				delimiter = 0
			}
			sb.WriteByte(c)
			continue
		}
		switch c {
		case '\'', '"', '`':
			delimiter = c
			isBytes = i > 0 && rule[i-1] == 'b'
			sb.WriteByte(c)
		case '#':
			end := ruleDataEnd(rule, i)
			sb.WriteString(rule[i:end])
			i = end - 1
		case '\\':
			if i+1 < len(rule) && rule[i+1] == '+' {
				sb.WriteByte('!')
				i++
				for i+1 < len(rule) && isASCIISpace(rule[i+1]) {
					i++
				}
			} else {
				sb.WriteByte(c)
			}
		default:
			sb.WriteByte(c)
		}
	}

	return sb.String()
}

// copyStringEscape copies one backslash escape starting at rule[i] == '\\'
// inside a native literal and returns the index of the last byte consumed.
// Well-formed Mangle escapes pass through untouched; anything else gets its
// backslash doubled so it parses as literal text instead of failing the lex.
func copyStringEscape(rule string, i int, sb *strings.Builder, isBytes bool) int {
	if i+1 >= len(rule) {
		sb.WriteString("\\\\")
		return i
	}
	next := rule[i+1]
	switch {
	case next == 'x' && i+3 < len(rule) && isLowerHexDigit(rule[i+2]) && isLowerHexDigit(rule[i+3]) &&
		(isBytes || hexValue(rule[i+2]) < 8):
		// Unescape accepts any byte in a byte string and ASCII in text.
		sb.WriteString(rule[i : i+4])
		return i + 3
	case next == 'u':
		if end, ok := unicodeEscapeEnd(rule, i); ok {
			sb.WriteString(rule[i:end])
			return end - 1
		}
	case isKnownEscape(next):
		sb.WriteByte('\\')
		sb.WriteByte(next)
		return i + 1
	}
	sb.WriteString("\\\\")
	return i
}

// unicodeEscapeEnd returns the end offset of a well-formed \u{h...} escape
// starting at rule[i] == '\\', or ok=false when malformed. The grammar
// demands 4-6 lowercase hex digits; anything else fails the lex.
func unicodeEscapeEnd(rule string, i int) (end int, ok bool) {
	if i+3 >= len(rule) || rule[i+1] != 'u' || rule[i+2] != '{' {
		return 0, false
	}
	j := i + 3
	digits := 0
	for j < len(rule) && isLowerHexDigit(rule[j]) && digits < 6 {
		j++
		digits++
	}
	if digits < 4 || j >= len(rule) || rule[j] != '}' {
		return 0, false
	}
	return j + 1, true
}

// isLowerHexDigit matches the grammar's HEXDIGIT fragment, which is
// lowercase-only: \xE9 fails the lex where \xe9 lexes (and then fails
// Unescape for being out of range — hence the hexValue check above).
func isLowerHexDigit(b byte) bool {
	return b >= '0' && b <= '9' || b >= 'a' && b <= 'f'
}

func hexValue(b byte) byte {
	if b <= '9' {
		return b - '0'
	}
	return b - 'a' + 10
}

func isASCIISpace(b byte) bool {
	switch b {
	case ' ', '\t', '\n', '\r', '\v', '\f':
		return true
	default:
		return false
	}
}

// isKnownEscape reports whether a backslash escape can be copied blindly into
// a Mangle literal. The set is exactly the lexer's
// STRING_ESCAPE_SEQ alternatives (parse/gen/Mangle.g4): \\ " n t ' plus the
// backslash-newline continuation. Notably \r \b \f \0 and \` are NOT valid --
// preserving them fails the parse with "token recognition error", so they
// fall through to backslash-doubling and parse as literal text. \x and \u
// need shape validation and are handled by copyStringEscape, not here.
//
// Do NOT add the backtick: a backtick inside a "..." string breaks the lex
// with or without a preceding backslash (proven by probe), and normalization preserves the quote style.
func isKnownEscape(b byte) bool {
	switch b {
	case '\\', '"', 'n', 't', '\'', '\n':
		return true
	default:
		return false
	}
}
