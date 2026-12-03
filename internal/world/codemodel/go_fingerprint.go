package codemodel

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"go/scanner"
	"go/token"
	"strings"
)

// GoFingerprintV1Prefix identifies Go fingerprints computed from native tokens.
const GoFingerprintV1Prefix = "go1:"

// GoFingerprintVersionMismatch reports that the retained hash cannot be
// compared as Go source evidence to the current token fingerprint.
func GoFingerprintVersionMismatch(retained, current string) bool {
	return strings.HasPrefix(current, GoFingerprintV1Prefix) && !strings.HasPrefix(retained, GoFingerprintV1Prefix)
}

// GoFileFingerprint uses the index's existing syntax result. Broken Go files
// need byte-wise identity because optional token layout assumes valid syntax.
func GoFileFingerprint(text string, parsed bool) string {
	if !parsed {
		return exactGoFingerprint(text)
	}
	return goFingerprint(text)
}

func exactGoFingerprint(text string) string {
	sum := sha256.Sum256(append([]byte{1}, text...))
	return GoFingerprintV1Prefix + hex.EncodeToString(sum[:8])
}

func goFingerprint(text string) string {
	var lexer scanner.Scanner
	file := token.NewFileSet().AddFile("", -1, len(text))
	lexer.Init(file, []byte(text), nil, scanner.ScanComments)

	// Each record contains the token kind and a length-framed spelling.
	// Frame punctuation too: adjacent tokens must not mimic a compound one.
	const chunkSize = 4096
	digest := sha256.New()
	encoded := make([]byte, 0, min(len(text)+1, chunkSize))
	encoded = append(encoded, 0) // domain for a token stream
	pendingSemicolons := 0
	var previousPos token.Pos
	var previousNewlines int
	var previousKind token.Token
	for {
		pos, kind, spelling := lexer.Scan()
		if lexer.ErrorCount > 0 {
			// The scanner can recover with partial tokens. Only exact text
			// can identify a lexically incomplete or invalid fragment.
			return exactGoFingerprint(text)
		}
		if kind == token.EOF {
			break
		}
		switch kind {
		case token.SEMICOLON:
			pendingSemicolons++
			continue
		case token.COMMENT:
			// Keep source comments, including statements meaningful to the
			// compiler, cgo or other Go tooling. Comments do not affect
			// whether an adjacent semicolon may be omitted.
		default:
			if pendingSemicolons != 0 && (kind == token.RPAREN || kind == token.RBRACE) {
				pendingSemicolons--
			}
			for ; pendingSemicolons > 0; pendingSemicolons-- {
				encoded = append(encoded, byte(token.SEMICOLON), 0)
			}
		}
		if previousPos.IsValid() && (kind == token.COMMENT || previousKind == token.COMMENT) {
			// Comment attachment and directive position can depend on a
			// line break or a blank line. Use physical lines even when a
			// comment changes the scanner's logical source coordinates.
			previousEnd := file.PositionFor(previousPos, false).Line + previousNewlines
			distance := file.PositionFor(pos, false).Line - previousEnd
			encoded = append(encoded, 0xff, byte(min(max(distance, 0), 2)))
		}
		encoded = append(encoded, byte(kind))
		encoded = binary.AppendUvarint(encoded, uint64(len(spelling)))
		encoded = append(encoded, spelling...)
		if len(encoded) >= chunkSize {
			digest.Write(encoded)
			encoded = encoded[:0]
		}
		previousPos, previousKind = pos, kind
		previousNewlines = 0
		if kind == token.COMMENT || kind == token.STRING {
			previousNewlines = strings.Count(spelling, "\n")
		}
	}
	for ; pendingSemicolons > 1; pendingSemicolons-- {
		encoded = append(encoded, byte(token.SEMICOLON), 0)
	}
	digest.Write(encoded)
	var sum [sha256.Size]byte
	return GoFingerprintV1Prefix + hex.EncodeToString(digest.Sum(sum[:0])[:8])
}
