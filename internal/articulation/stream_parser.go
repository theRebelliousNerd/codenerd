package articulation

import (
	"encoding/json"
	"strings"
	"unicode/utf8"
)

// surfaceKeyName is the surface_response object key the streaming parser
// hunts for, matched by its decoded spelling and case-insensitively (as the
// final parser matches it), only at envelope depth in key position.
const surfaceKeyName = "surface_response"

// maxStreamKeyBytes is the longest spelling of the surface key worth holding
// a chunk for: every character of the name written as a \uXXXX escape (6 bytes
// each) plus the two quotes. A key string longer than this is not the surface
// key however it decodes.
const maxStreamKeyBytes = len(surfaceKeyName)*6 + 2

// StreamParser extracts surface_response incrementally from a streaming JSON
// envelope. Feed it chunks as they arrive; each call returns the newly
// arrived surface text (already-decoded: escapes resolved, complete runes
// only).
//
// Single-owner and stateful: one parser per stream, one goroutine. The caller
// retains the original reply for final admission; only an incomplete key,
// escape, or rune crosses a chunk boundary here.
type StreamParser struct {
	pending     string
	markerFound bool
	colonFound  bool
	inSurface   bool
	completed   bool
	// Structural tracking for the pre-surface scan: depth counts object braces
	// outside strings, arrayDepth excludes array values, and topLevelExpectKey
	// accepts surface_response only in a top-level object key position.
	depth             int
	arrayDepth        int
	topLevelExpectKey bool
	inString          bool
	strEsc            bool
}

// NewStreamParser creates a new streaming parser.
func NewStreamParser() *StreamParser {
	return &StreamParser{}
}

// ProcessChunk feeds a chunk of the stream and returns newly arrived surface
// text. Returns "" when the chunk holds no new surface bytes (still inside
// the control packet, or the surface already completed).
func (p *StreamParser) ProcessChunk(chunk string) string {
	if p.completed || chunk == "" {
		return ""
	}
	if p.pending == "" {
		return p.process(chunk)
	}
	var out strings.Builder
	// Join only enough bytes to finish a pending token, even if the provider
	// delivers the rest of the reply in one large chunk.
	for p.pending != "" && chunk != "" && !p.completed {
		n := min(len(chunk), maxStreamKeyBytes-len(p.pending))
		prefix := p.pending + chunk[:n]
		p.pending = ""
		out.WriteString(p.process(prefix))
		chunk = chunk[n:]
	}
	if !p.completed && chunk != "" {
		out.WriteString(p.process(chunk))
	}
	return out.String()
}

func (p *StreamParser) process(data string) string {
	var out strings.Builder
	for i := 0; i < len(data); i++ {
		c := data[i]

		if p.inSurface {
			switch c {
			case '"':
				p.inSurface = false
				p.completed = true
				return out.String()
			case '\\':
				consumed, r, hold := streamSurfaceEscape(data[i:])
				if hold {
					p.pending = strings.Clone(data[i:])
					return out.String()
				}
				out.WriteRune(r)
				i += consumed - 1
			default:
				if c < utf8.RuneSelf {
					out.WriteByte(c)
					continue
				}
				if !utf8.FullRuneInString(data[i:]) {
					p.pending = strings.Clone(data[i:])
					return out.String()
				}
				r, size := utf8.DecodeRuneInString(data[i:])
				out.WriteRune(r)
				i += size - 1
			}
			continue
		}

		// Pre-surface structural scan.
		if p.strEsc {
			p.strEsc = false
			continue
		}
		if p.inString {
			if c == '\\' {
				p.strEsc = true
			} else if c == '"' {
				p.inString = false
			}
			continue
		}
		if c == '"' {
			// The value's opening quote: the marker and colon already matched.
			if p.markerFound && p.colonFound {
				p.inSurface = true
				continue
			}
			// A key candidate was followed by another string without a colon.
			// Treat the new string as ordinary input, even if it repeats the
			// surface key, because the envelope is malformed at this point.
			if p.markerFound {
				p.markerFound = false
				p.colonFound = false
				p.inString = true
				continue
			}
			// A provider can split anywhere, including inside this key. A key
			// is its decoded spelling (the final parser's rule), so hold at
			// the opening quote until the closing quote has arrived, then
			// decode and compare. A string that runs past any possible
			// spelling of the name is some other key.
			if p.depth == 1 && p.arrayDepth == 0 && p.topLevelExpectKey {
				name, closed, complete := scanStreamKey(data[i:])
				if !complete {
					p.pending = strings.Clone(data[i:])
					return out.String()
				}
				p.topLevelExpectKey = false
				if closed > 0 && strings.EqualFold(name, surfaceKeyName) {
					p.markerFound = true
					i += closed - 1
					continue
				}
			}
			// This is another complete string key/value. Skip it as ordinary
			// JSON.
			p.inString = true
			continue
		}
		// Track the bytes after a complete surface key across chunk calls.
		// This keeps arbitrarily split whitespace linear: the key prefix is
		// held only while incomplete, then each byte is consumed once.
		if p.markerFound {
			if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
				continue
			}
			if !p.colonFound && c == ':' {
				p.colonFound = true
				continue
			}
			// The key is not followed by a string value, or the would-be
			// surface value is a non-string JSON value.
			if p.colonFound {
				p.markerFound = false
				p.colonFound = false
			} else if c != ':' {
				p.markerFound = false
			}
		}
		switch c {
		case '{':
			if p.depth == 0 && p.arrayDepth == 0 {
				p.topLevelExpectKey = true
			}
			p.depth++
		case '}':
			if p.depth > 0 {
				p.depth--
			}
			if p.depth == 0 {
				p.topLevelExpectKey = false
			}
		case '[':
			p.arrayDepth++
		case ']':
			if p.arrayDepth > 0 {
				p.arrayDepth--
			}
		case ',':
			if p.depth == 1 && p.arrayDepth == 0 {
				p.topLevelExpectKey = true
			}
		}
	}

	return out.String()
}

// streamSurfaceEscape decodes an escape or waits for just the bytes it needs.
func streamSurfaceEscape(data string) (size int, r rune, hold bool) {
	if len(data) < 2 {
		return 0, 0, true
	}
	switch data[1] {
	case 'u':
		return decodeStreamEscape(data, 0)
	case 'b':
		return 2, '\b', false
	case 'f':
		return 2, '\f', false
	case 'n':
		return 2, '\n', false
	case 'r':
		return 2, '\r', false
	case 't':
		return 2, '\t', false
	default:
		if !utf8.FullRuneInString(data[1:]) {
			return 0, 0, true
		}
		r, size := utf8.DecodeRuneInString(data[1:])
		return size + 1, r, false
	}
}

// scanStreamKey reads the string literal that opens data (data[0] is its
// opening quote). It reports the decoded value and the literal's byte length
// when the closing quote is present; complete is false only when more bytes
// could still finish a literal short enough to matter, so the caller waits. A
// literal that is too long to be the surface key, or does not decode, returns
// complete with closed == 0 and the caller skips it as an ordinary string.
func scanStreamKey(data string) (name string, closed int, complete bool) {
	limit := min(len(data), maxStreamKeyBytes)
	escaped := false
	for j := 1; j < limit; j++ {
		c := data[j]
		if escaped {
			escaped = false
			continue
		}
		if c == '\\' {
			escaped = true
			continue
		}
		if c == '"' {
			if err := json.Unmarshal([]byte(data[:j+1]), &name); err != nil {
				return "", 0, true
			}
			return name, j + 1, true
		}
	}
	if len(data) < maxStreamKeyBytes {
		return "", 0, false
	}
	return "", 0, true
}
