package codemodel

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"sort"

	"codenerd/internal/mangle"
)

// MangleFingerprintV1Prefix identifies fingerprints made from native lexical tokens.
const MangleFingerprintV1Prefix = "mg1:"

type mangleFingerprintSource struct {
	text  string
	spans []mangle.SourceTokenSpan
	lexed bool
	crlf  []int // Normalized byte offsets with one extra original byte.
}

func mangleFingerprint(text string) string {
	spans, ok := mangle.SourceTokenSpans(text)
	source := mangleFingerprintSource{text: text, spans: spans, lexed: ok}
	return source.fingerprint(0, len(text))
}

// ParseMangleForStructure prepares one lexical view for the whole file's spec
// fingerprint and all declaration spans, without adding work to ordinary edits.
func ParseMangleForStructure(path, raw string) *File {
	f := ParseMangle(path, raw)
	source := &mangleFingerprintSource{text: raw}
	if f.Parsed {
		source.spans, source.lexed = mangle.SourceTokenSpans(raw)
	}
	// Structure ranges use the editor's normalized source. Keep raw spelling
	// for literals (where CR is data) and map just the removed CRLF bytes.
	if len(raw) != len(f.Source) {
		for i := 0; i+1 < len(raw); i++ {
			if raw[i] == '\r' && raw[i+1] == '\n' {
				source.crlf = append(source.crlf, i-len(source.crlf))
			}
		}
	}
	f.mangleFingerprintSource = source
	return f
}

// MangleStructureFingerprint returns the file print when e is nil, or the
// print of one element when the structure model has an original-source view.
func (f *File) MangleStructureFingerprint(e *Element) string {
	source := f.mangleFingerprintSource
	if source == nil {
		if e == nil {
			return mangleFingerprint(f.Source)
		}
		return mangleFingerprint(f.Text(e))
	}
	if e == nil {
		return source.fingerprint(0, len(source.text))
	}
	start := e.Start + sort.SearchInts(source.crlf, e.Start)
	end := e.End + sort.SearchInts(source.crlf, e.End)
	return source.fingerprint(start, end)
}

func (source mangleFingerprintSource) fingerprint(start, end int) string {
	if start < 0 || end < start || end > len(source.text) {
		return exactMangleFingerprint("")
	}
	text := source.text[start:end]
	if !source.lexed {
		return exactMangleFingerprint(text)
	}
	const chunkSize = 4096
	digest := sha256.New()
	encoded := make([]byte, 0, min(len(text)+1, chunkSize))
	encoded = append(encoded, 0)
	i := sort.Search(len(source.spans), func(i int) bool { return source.spans[i].End > start })
	for ; i < len(source.spans) && source.spans[i].Start < end; i++ {
		span := source.spans[i]
		if span.Start < start || span.End > end {
			return exactMangleFingerprint(text)
		}
		spelling := source.text[span.Start:span.End]
		encoded = binary.AppendUvarint(encoded, uint64(len(spelling)))
		encoded = append(encoded, spelling...)
		if len(encoded) >= chunkSize {
			digest.Write(encoded)
			encoded = encoded[:0]
		}
	}
	digest.Write(encoded)
	var sum [sha256.Size]byte
	return MangleFingerprintV1Prefix + hex.EncodeToString(digest.Sum(sum[:0])[:8])
}

func exactMangleFingerprint(text string) string {
	sum := sha256.Sum256(append([]byte{1}, text...))
	return MangleFingerprintV1Prefix + hex.EncodeToString(sum[:8])
}
