package codemodel

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strings"
)

// CompiledFingerprintV1Prefix identifies exact source for supported declaration models.
const CompiledFingerprintV1Prefix = "compiled1:"

// UsesExactCompiledFingerprint reports which declaration models use exact
// source instead of unproven layout equivalence.
func UsesExactCompiledFingerprint(lang string) bool {
	switch lang {
	case LangC, LangCPP, LangCSharp, LangJava, LangRust, LangKotlin, LangSwift, LangRuby, LangPHP, LangCSS, LangHTML, LangNPMManifest, LangOpenAPI, LangVue, LangSvelte, LangGraphQL, LangAstro:
		return true
	default:
		return false
	}
}

func compiledFingerprint(lang, text string) string {
	sum := sha256.Sum256([]byte(text))
	return CompiledFingerprintV1Prefix + lang + ":" + hex.EncodeToString(sum[:8])
}

// compiledFingerprintSource records the raw text only when parser
// normalization changed it. The normalized offset of each collapsed CRLF
// is enough to map element endpoints without changing model coordinates.
type compiledFingerprintSource struct {
	raw  string
	crlf []int
}

func newCompiledFingerprintSource(raw string) *compiledFingerprintSource {
	source := &compiledFingerprintSource{raw: raw}
	for offset := 0; offset < len(raw); {
		lineEnd := strings.Index(raw[offset:], "\r\n")
		if lineEnd < 0 {
			break
		}
		offset += lineEnd
		source.crlf = append(source.crlf, offset-len(source.crlf))
		offset += 2
	}
	return source
}

func (f *File) compiledStructureFingerprint(e *Element) string {
	raw := f.Source
	if f.compiledSource != nil {
		raw = f.compiledSource.raw
	}
	if e == nil {
		return compiledFingerprint(f.Language, raw)
	}
	if e.Start < 0 || e.End < e.Start || e.End > len(f.Source) {
		return compiledFingerprint(f.Language, "")
	}
	start, end := e.Start, e.End
	if f.compiledSource != nil {
		// A boundary at the normalized LF is before its raw CRLF. A
		// boundary after it advances by an extra byte.
		start += sort.SearchInts(f.compiledSource.crlf, start)
		end += sort.SearchInts(f.compiledSource.crlf, end)
	}
	return compiledFingerprint(f.Language, raw[start:end])
}
