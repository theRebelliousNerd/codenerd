package codemodel

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"sort"
	"strings"

	sitter "github.com/smacker/go-tree-sitter"
	"github.com/smacker/go-tree-sitter/python"
)

// PythonFingerprintV1Prefix identifies the format based on native token spans.
const PythonFingerprintV1Prefix = "py1:"

type pythonTokenSpan struct{ start, end int }

// pythonFingerprint is the standalone path. StructureIndex takes spans from
// the tree already used for its complete Python model instead.
func pythonFingerprint(text string) string {
	text = Normalize(text)
	parser := sitter.NewParser()
	defer parser.Close()
	parser.SetLanguage(python.GetLanguage())
	tree, err := parser.ParseCtx(context.Background(), nil, []byte(text))
	if err != nil || tree == nil {
		return exactPythonFingerprint(text)
	}
	defer tree.Close()
	root := tree.RootNode()
	return fingerprintPythonRange(text, pythonTokenSpans(root, text), 0, len(text))
}

// pythonTokenSpans collects disjoint, ordered leaf spans, treating an entire
// native string as opaque, even when the grammar exposes interpolation
// children. Unaccounted non-trivia bytes or parser recovery invalidate the
// whole token view.
func pythonTokenSpans(root *sitter.Node, source string) []pythonTokenSpan {
	if root == nil || root.HasError() {
		return nil
	}
	spans := make([]pythonTokenSpan, 0)
	cursor := sitter.NewTreeCursor(root)
	defer cursor.Close()
	previousEnd := 0
	for {
		node := cursor.CurrentNode()
		if node.ChildCount() > 0 && node.Type() != "string" && cursor.GoToFirstChild() {
			continue
		}
		start, end := int(node.StartByte()), int(node.EndByte())
		if start < end {
			if start < previousEnd || end > len(source) || !pythonTrivia(source[previousEnd:start]) {
				return nil
			}
			spans = append(spans, pythonTokenSpan{start, end})
			previousEnd = end
		}
		for !cursor.GoToNextSibling() {
			if !cursor.GoToParent() {
				if !pythonTrivia(source[previousEnd:]) {
					return nil
				}
				return spans
			}
		}
	}
}

func pythonTrivia(gap string) bool {
	for i := 0; i < len(gap); i++ {
		switch gap[i] {
		case ' ', '\t', '\n', '\f':
		default:
			return false
		}
	}
	return true
}

func exactPythonFingerprint(text string) string {
	sum := sha256.Sum256(append([]byte{1}, text...))
	return PythonFingerprintV1Prefix + hex.EncodeToString(sum[:8])
}

func fingerprintPythonRange(src string, spans []pythonTokenSpan, start, end int) string {
	if spans == nil {
		return exactPythonFingerprint(src[start:end])
	}
	const chunkSize = 4096
	digest := sha256.New()
	encoded := make([]byte, 0, min(end-start+1, chunkSize))
	encoded = append(encoded, 0) // domain for an observed token stream
	i := sort.Search(len(spans), func(i int) bool { return spans[i].end > start })
	previousEnd := start
	for ; i < len(spans) && spans[i].start < end; i++ {
		span := spans[i]
		if span.start < previousEnd || span.end > end {
			// A model range must cover complete observed tokens.
			return exactPythonFingerprint(src[start:end])
		}
		gap := src[previousEnd:span.start]
		if lineBreak := strings.LastIndexByte(gap, '\n'); lineBreak >= 0 || previousEnd == start {
			indent := gap[lineBreak+1:]
			encoded = append(encoded, 1)
			encoded = binary.AppendUvarint(encoded, uint64(len(indent)))
			encoded = append(encoded, indent...)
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
	return PythonFingerprintV1Prefix + hex.EncodeToString(digest.Sum(sum[:0])[:8])
}

// StructureFingerprint returns the Python file identity (e nil) or its
// declaration identity. The structure parser supplies the shared token spans.
// Broken source and any ranges without token proof keep their byte spelling.
func (f *File) StructureFingerprint(e *Element) string {
	if f.Language != LangPython {
		if e == nil {
			return Fingerprint(f.Language, f.Source)
		}
		return Fingerprint(f.Language, f.Text(e))
	}
	if e == nil {
		return fingerprintPythonRange(f.Source, f.pythonTokens, 0, len(f.Source))
	}
	if e.Start < 0 || e.End < e.Start || e.End > len(f.Source) {
		return exactPythonFingerprint("")
	}
	return fingerprintPythonRange(f.Source, f.pythonTokens, e.Start, e.End)
}
