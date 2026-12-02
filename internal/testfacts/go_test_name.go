package testfacts

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// GoTestNameHasPrefix implements cmd/go's name boundary for a discovery
// prefix. Function signatures and example naming rules are separate checks.
func GoTestNameHasPrefix(name, prefix string) bool {
	suffix, ok := strings.CutPrefix(name, prefix)
	if !ok {
		return false
	}
	first, _ := utf8.DecodeRuneInString(suffix)
	return !unicode.IsLower(first)
}
