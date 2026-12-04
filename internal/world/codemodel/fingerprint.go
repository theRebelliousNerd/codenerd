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
// Script languages retain native token spans and physical line boundaries,
// including Python indentation. Mangle and SQL preserve native token spelling.
// Supported compiled languages use exact source. Other languages use
// legacy whitespace folding. Revision identifies
// exact source text under its existing newline convention.
func Fingerprint(lang, text string) string {
	if lang == LangGo {
		return goFingerprint(text)
	}
	if IsScriptLang(lang) {
		return scriptFingerprint(lang, text)
	}
	if lang == LangMangle {
		return mangleFingerprint(text)
	}
	if lang == LangSQL {
		return parseSQL("", text, true).sqlStructureFingerprint(nil)
	}
	if UsesExactCompiledFingerprint(lang) {
		return compiledFingerprint(lang, text)
	}
	h := sha256.New()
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

// FingerprintVersionMismatch reports that a retained digest cannot be
// compared in the current native source fingerprint format.
func FingerprintVersionMismatch(retained, current string) bool {
	for _, prefix := range []string{GoFingerprintV1Prefix, PythonFingerprintV1Prefix, ECMAFingerprintV1Prefix, MangleFingerprintV1Prefix, SQLFingerprintV1Prefix, CompiledFingerprintV1Prefix} {
		if strings.HasPrefix(current, prefix) {
			return !strings.HasPrefix(retained, prefix)
		}
	}
	return false
}
