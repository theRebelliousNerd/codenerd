package codemodel

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"sort"
	"strings"

	sitter "github.com/smacker/go-tree-sitter"
)

// PythonFingerprintV1Prefix identifies the format based on native token spans.
const PythonFingerprintV1Prefix = "py1:"

// ECMAFingerprintV1Prefix identifies native JavaScript-family fingerprints.
const ECMAFingerprintV1Prefix = "ecma1:"

type scriptTokenSpan struct{ start, end int }

// scriptFingerprint is the standalone path. StructureIndex takes spans
// from the tree already used for its complete model instead.
func scriptFingerprint(lang, text string) string {
	text = Normalize(text)
	parser := sitter.NewParser()
	defer parser.Close()
	path := "source.js"
	switch lang {
	case LangPython:
		path = "source.py"
	case LangTypeScript:
		path = "source.ts"
	case LangTSX:
		path = "source.tsx"
	}
	parser.SetLanguage(scriptGrammar(path))
	tree, err := parser.ParseCtx(context.Background(), nil, []byte(text))
	if err != nil || tree == nil {
		return exactScriptFingerprint(lang, text)
	}
	defer tree.Close()
	root := tree.RootNode()
	return fingerprintScriptRange(lang, text, scriptTokenSpans(lang, root, text), 0, len(text))
}

// scriptTokenSpans collects disjoint, ordered leaves and opaque source
// regions. Unaccounted non-trivia bytes or parser recovery invalidate the
// whole token view.
func scriptTokenSpans(lang string, root *sitter.Node, source string) []scriptTokenSpan {
	if root == nil || root.HasError() {
		return nil
	}
	spans := make([]scriptTokenSpan, 0, min(len(source)/8, 2048))
	cursor := sitter.NewTreeCursor(root)
	defer cursor.Close()
	previousEnd := 0
	for {
		node := cursor.CurrentNode()
		if node.ChildCount() > 0 && !opaqueScriptToken(lang, node.Type()) && cursor.GoToFirstChild() {
			continue
		}
		start, end := int(node.StartByte()), int(node.EndByte())
		if start < end {
			if start < previousEnd || end > len(source) || !scriptTrivia(source[previousEnd:start]) {
				return nil
			}
			spans = append(spans, scriptTokenSpan{start, end})
			previousEnd = end
		}
		for !cursor.GoToNextSibling() {
			if !cursor.GoToParent() {
				if !scriptTrivia(source[previousEnd:]) {
					return nil
				}
				return spans
			}
		}
	}
}

func scriptTrivia(gap string) bool {
	for i := 0; i < len(gap); i++ {
		switch gap[i] {
		case ' ', '\t', '\n', '\f':
		default:
			return false
		}
	}
	return true
}

func opaqueScriptToken(lang, kind string) bool {
	switch kind {
	case "string":
		return true
	case "template_string", "regex", "jsx_element", "jsx_fragment", "jsx_self_closing_element":
		// Text inside these nodes can be significant even where the
		// grammar leaves a gap between its children.
		return lang != LangPython
	default:
		return false
	}
}

func scriptFingerprintPrefix(lang string) string {
	if lang == LangPython {
		return PythonFingerprintV1Prefix
	}
	return ECMAFingerprintV1Prefix
}

func scriptFingerprintDomain(lang string, domain byte) []byte {
	buf := []byte{domain}
	if lang != LangPython {
		buf = append(buf, lang...)
		buf = append(buf, 0)
	}
	return buf
}

func exactScriptFingerprint(lang, text string) string {
	sum := sha256.Sum256(append(scriptFingerprintDomain(lang, 1), text...))
	return scriptFingerprintPrefix(lang) + hex.EncodeToString(sum[:8])
}

func fingerprintScriptRange(lang, src string, spans []scriptTokenSpan, start, end int) string {
	if spans == nil {
		return exactScriptFingerprint(lang, src[start:end])
	}
	const chunkSize = 4096
	digest := sha256.New()
	encoded := make([]byte, 0, min(end-start+1, chunkSize))
	encoded = append(encoded, scriptFingerprintDomain(lang, 0)...)
	i := sort.Search(len(spans), func(i int) bool { return spans[i].end > start })
	previousEnd := start
	for ; i < len(spans) && spans[i].start < end; i++ {
		span := spans[i]
		if span.start < previousEnd || span.end > end {
			// A model range must cover complete observed tokens.
			return exactScriptFingerprint(lang, src[start:end])
		}
		gap := src[previousEnd:span.start]
		lineBreak := strings.LastIndexByte(gap, '\n')
		if lang == LangPython {
			if lineBreak >= 0 || previousEnd == start {
				indent := gap[lineBreak+1:]
				encoded = append(encoded, 1)
				encoded = binary.AppendUvarint(encoded, uint64(len(indent)))
				encoded = append(encoded, indent...)
			}
		} else if lineBreak >= 0 && previousEnd != start {
			// The presence of a physical break matters for ASI, return,
			// throw, postfix operators and other restricted productions.
			encoded = append(encoded, 1)
		}
		spelling := src[span.start:span.end]
		encoded = append(encoded, 2)
		encoded = binary.AppendUvarint(encoded, uint64(len(spelling)))
		encoded = append(encoded, spelling...)
		if len(encoded) >= chunkSize {
			digest.Write(encoded)
			encoded = encoded[:0]
		}
		previousEnd = span.end
	}
	digest.Write(encoded)
	var sum [sha256.Size]byte
	return scriptFingerprintPrefix(lang) + hex.EncodeToString(digest.Sum(sum[:0])[:8])
}

// StructureFingerprint returns a file identity (e nil) or a declaration
// identity. Models retain the evidence recorded by the structure parser.
func (f *File) StructureFingerprint(e *Element) string {
	if f.Language == LangMangle {
		return f.MangleStructureFingerprint(e)
	}
	if f.Language == LangSQL {
		return f.sqlStructureFingerprint(e)
	}
	if UsesExactCompiledFingerprint(f.Language) {
		return f.compiledStructureFingerprint(e)
	}
	if !IsScriptLang(f.Language) {
		if e == nil {
			return Fingerprint(f.Language, f.Source)
		}
		return Fingerprint(f.Language, f.Text(e))
	}
	if e == nil {
		return fingerprintScriptRange(f.Language, f.Source, f.scriptTokens, 0, len(f.Source))
	}
	if e.Start < 0 || e.End < e.Start || e.End > len(f.Source) {
		return exactScriptFingerprint(f.Language, "")
	}
	return fingerprintScriptRange(f.Language, f.Source, f.scriptTokens, e.Start, e.End)
}
