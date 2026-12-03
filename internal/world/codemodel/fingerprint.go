package codemodel

import (
	"crypto/sha256"
	"encoding/hex"
	"hash"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Fingerprint identifies source content with its supported layout folding.
// Go uses native token boundaries and preserves literal and comment spelling.
// Python keeps indentation and line structure; other languages use legacy
// whitespace folding. Revision always identifies exact source text.
func Fingerprint(lang, text string) string {
	if lang == LangGo {
		return goFingerprint(text)
	}
	h := sha256.New()
	if lang == LangPython {
		foldLines(h, Normalize(text))
	} else {
		j := joiner{h: h}
		start := -1
		for i, r := range text {
			if unicode.IsSpace(r) {
				if start >= 0 {
					j.token(text[start:i])
					start = -1
				}
			} else if start < 0 {
				start = i
			}
		}
		if start >= 0 {
			j.token(text[start:])
		}
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// joiner writes whitespace-separated tokens, keeping a space only where the
// previous token ends and the next begins with a word character.
type joiner struct {
	h        hash.Hash
	wrote    bool
	prevWord bool
}

func (j *joiner) token(tok string) {
	first, _ := utf8.DecodeRuneInString(tok)
	last, _ := utf8.DecodeLastRuneInString(tok)
	if j.wrote && j.prevWord && isWordRune(first) {
		j.h.Write([]byte{' '})
	}
	j.h.Write([]byte(tok))
	j.wrote, j.prevWord = true, isWordRune(last)
}

func isWordRune(r rune) bool { return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) }

func foldLines(h hash.Hash, text string) {
	for _, line := range strings.Split(text, "\n") {
		words := strings.Fields(line)
		if len(words) == 0 {
			continue
		}
		h.Write([]byte(line[:len(line)-len(strings.TrimLeft(line, " \t"))]))
		j := joiner{h: h}
		for _, w := range words {
			j.token(w)
		}
		h.Write([]byte{'\n'})
	}
}
