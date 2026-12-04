package codemodel

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// ReplaceCSSDeclarationBlock replaces exactly one grammar-owned qualified
// rule block. It preserves the original bytes outside that range.
func (f *File) ReplaceCSSDeclarationBlock(raw, key, block string) (string, *Outcome, error) {
	if f.Language != LangCSS {
		return "", nil, fmt.Errorf("CSS declaration block replacement requires a CSS file")
	}
	if !f.Parsed {
		return "", nil, fmt.Errorf("CSS declaration block replacement requires a file without syntax errors: %v", f.Err)
	}
	element := f.Element(key)
	if element == nil {
		return "", nil, fmt.Errorf("body_only requires an existing qualified CSS rule")
	}
	span, ok := f.cssDeclarationBlocks[element.Start]
	if !ok {
		return "", nil, fmt.Errorf("body_only requires a qualified CSS rule with a declaration-only block")
	}
	if !strings.HasPrefix(block, "{") || !strings.HasSuffix(block, "}") {
		return "", nil, fmt.Errorf("source must be one brace-delimited CSS declaration block")
	}
	// CSS input preprocessing replaces NUL, form feed and invalid UTF-8.
	// Keep the edit proof within the parser's normalized UTF-8 input.
	if !utf8.ValidString(raw) || !utf8.ValidString(block) || strings.ContainsAny(raw, "\x00\f") || strings.ContainsAny(block, "\x00\f") {
		return "", nil, fmt.Errorf("CSS block replacement requires UTF-8 without NUL or form-feed characters")
	}
	if Normalize(raw) != f.Source {
		return "", nil, fmt.Errorf("CSS source does not match the parsed file")
	}
	start, end := rawBlockSpan(raw, span)
	data := raw[:start] + block + raw[end:]
	nf := parseCompiled(f.Path, data, false)
	if !nf.Parsed {
		return "", nil, fmt.Errorf("replacement has CSS syntax errors: %v", nf.Err)
	}
	replacement := nf.Element(key)
	wantSpan := sourceBlockSpan{start: span.start, end: span.start + len(Normalize(block))}
	if replacement == nil || nf.cssDeclarationBlocks[replacement.Start] != wantSpan ||
		!sameCSSRuleRanges(f.Elements, nf.Elements, span.end, wantSpan.end-span.end) {
		return "", nil, fmt.Errorf("source must replace exactly one CSS declaration block without changing other rules")
	}
	return data, &Outcome{File: nf, Touched: []*Element{replacement}}, nil
}

func sameCSSRuleRanges(before, after []Element, boundary, shift int) bool {
	if len(before) != len(after) {
		return false
	}
	moved := func(offset int) int {
		if offset >= boundary {
			return offset + shift
		}
		return offset
	}
	for i := range before {
		old, next := &before[i], &after[i]
		if old.Key != next.Key || old.Kind != next.Kind || old.Name != next.Name || old.Receiver != next.Receiver ||
			moved(old.Start) != next.Start || moved(old.End) != next.End ||
			moved(old.NameStart) != next.NameStart || moved(old.NameEnd) != next.NameEnd {
			return false
		}
	}
	return true
}
