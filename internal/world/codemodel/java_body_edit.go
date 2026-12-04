package codemodel

import (
	"fmt"
	"strings"
)

// sourceBlockSpan stores grammar-owned block offsets in normalized source.
type sourceBlockSpan struct {
	start, end int
}

// ReplaceJavaMethodBody plans an exact replacement of a Java method block.
// Raw is the original file before line-ending normalization. The returned
// source incorporates the supplied block without rewriting surrounding bytes.
func (f *File) ReplaceJavaMethodBody(raw, key, block string) (string, *Outcome, error) {
	if f.Language != LangJava {
		return "", nil, fmt.Errorf("body_only replacement is available only for Java methods")
	}
	if !f.Parsed {
		return "", nil, fmt.Errorf("Java method replacement requires a file without syntax errors: %v", f.Err)
	}
	element := f.Element(key)
	if element == nil {
		return "", nil, fmt.Errorf("body_only requires an existing Java method with a body")
	}
	span, ok := f.javaMethodBodies[element.Start]
	if !ok {
		return "", nil, fmt.Errorf("body_only requires an existing Java method with a body")
	}
	if !strings.HasPrefix(block, "{") || !strings.HasSuffix(block, "}") {
		return "", nil, fmt.Errorf("source must be one brace-delimited Java method block")
	}
	// Java translates eligible Unicode escapes before lexing. The grammar
	// receives source as written, so refuse these when editing byte spans.
	if strings.Contains(raw, `\u`) || strings.Contains(block, `\u`) {
		return "", nil, fmt.Errorf("Java body replacement is unavailable with Unicode escape sequences")
	}
	if Normalize(raw) != f.Source {
		return "", nil, fmt.Errorf("Java source does not match the parsed file")
	}
	start, end := rawBlockSpan(raw, span)
	data := raw[:start] + block + raw[end:]
	nf := parseCompiled(f.Path, data, false)
	if !nf.Parsed {
		return "", nil, fmt.Errorf("replacement has Java syntax errors: %v", nf.Err)
	}
	replacement := nf.Element(key)
	wantSpan := sourceBlockSpan{start: span.start, end: span.start + len(Normalize(block))}
	if replacement == nil || nf.javaMethodBodies[replacement.Start] != wantSpan {
		return "", nil, fmt.Errorf("source must replace exactly one Java method block")
	}
	return data, &Outcome{File: nf, Touched: []*Element{replacement}}, nil
}

// rawBlockSpan maps normalized offsets back to raw bytes. Only CRLF pairs
// change the offset; standalone CR bytes normalize without changing width.
func rawBlockSpan(raw string, span sourceBlockSpan) (start, end int) {
	if !strings.Contains(raw, "\r\n") {
		return span.start, span.end
	}
	for offset := 0; offset < span.end; offset++ {
		if offset == span.start {
			start = end
		}
		if raw[end] == '\r' && end+1 < len(raw) && raw[end+1] == '\n' {
			end++
		}
		end++
	}
	return start, end
}
