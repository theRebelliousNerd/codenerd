package codemodel

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"

	htmltoken "golang.org/x/net/html"
)

const KindHTMLElement Kind = "html_element"

// openHTMLTag tracks the latest written opening tag of a name. Following
// explicit closing tags can end a range, but never create an element.
type openHTMLTag struct {
	name    string
	element int
	prior   int
}

func parseHTML(path, raw string, structure bool) *File {
	f := newFile(path, LangHTML, Normalize(raw))
	if structure && f.Source != raw {
		f.compiledSource = newCompiledFingerprintSource(raw)
	}

	tokenizer := htmltoken.NewTokenizer(strings.NewReader(f.Source))
	latest := make(map[string]int)
	var stack []openHTMLTag
	var offset int
	for {
		kind := tokenizer.Next()
		start := offset
		offset += len(tokenizer.Raw())
		switch kind {
		case htmltoken.ErrorToken:
			// Reader EOF without an unconsumed token is the normal end.
			if start < len(f.Source) {
				f.addHTMLIncompleteTag(start)
			} else {
				f.Parsed = true
			}
			f.finishHTMLRanges()
			return f
		case htmltoken.StartTagToken, htmltoken.SelfClosingTagToken:
			tag, attrs := tokenizer.TagName()
			name := string(tag)
			index := f.addHTMLTag(start, offset, name, htmlTagID(tokenizer, attrs))
			// A trailing slash cannot end an HTML raw-text or RCDATA
			// opening tag. Keep the tokenizer in that mode and retain
			// the matching written close when there is one.
			if !voidHTMLTag(name) && (kind == htmltoken.StartTagToken || rawHTMLTag(name)) {
				stack = append(stack, openHTMLTag{name: name, element: index, prior: latest[name]})
				latest[name] = len(stack)
			}
		case htmltoken.EndTagToken:
			tag, _ := tokenizer.TagName()
			index := latest[string(tag)]
			if index == 0 {
				continue
			}
			f.Elements[stack[index-1].element].End = offset
			// Any intervening tags without matching closes keep their opening
			// spans. Retire these opens so later closes cannot cross ranges.
			for i := len(stack) - 1; i >= index-1; i-- {
				open := stack[i]
				if open.prior == 0 {
					delete(latest, open.name)
				} else {
					latest[open.name] = open.prior
				}
			}
			stack = stack[:index-1]
		}
	}
}

func htmlTagID(tokenizer *htmltoken.Tokenizer, more bool) string {
	for more {
		var key, value []byte
		key, value, more = tokenizer.TagAttr()
		if string(key) == "id" {
			return string(value)
		}
	}
	return ""
}

func (f *File) addHTMLTag(start, end int, name, id string) int {
	nameStart := start + 1
	nameEnd := strings.IndexAny(f.Source[nameStart:end], " \t\n\f/>") + nameStart
	key := url.QueryEscape(name)
	if id != "" {
		key += "#" + url.QueryEscape(id)
	}
	index := len(f.Elements)
	f.Elements = append(f.Elements, Element{
		Key: key, Kind: KindHTMLElement, Name: f.Source[nameStart:nameEnd],
		Start: start, End: end, NameStart: nameStart, NameEnd: nameEnd,
		StartLine: f.LineOf(start), DeclLine: f.LineOf(start),
		Signature: strings.ReplaceAll(f.Source[start:end], "\n", " "),
	})
	return index
}

func (f *File) addHTMLIncompleteTag(start int) {
	line := f.LineOf(start)
	column := start - f.LineStart(line) + 1
	const message = "incomplete HTML token"
	f.Err = fmt.Errorf("syntax error at %d:%d: %s", line, column, message)
	f.Errors = []SyntaxError{{Line: line, Column: column, Msg: message}}
	f.Elements = append(f.Elements, Element{
		Key: "syntax_error@" + strconv.Itoa(start), Kind: KindSyntaxError,
		Start: start, End: len(f.Source), StartLine: line, DeclLine: line, Err: message,
	})
}

func (f *File) finishHTMLRanges() {
	counts := make(map[string]int)
	for _, e := range f.Elements {
		counts[e.Key]++
	}
	ordinals := make(map[string]int)
	for i := range f.Elements {
		e := &f.Elements[i]
		// Header and end are reserved for file-level addresses.
		if counts[e.Key] > 1 || e.Key == HeaderKey || e.Key == EndKey {
			ordinals[e.Key]++
			e.Key += "@" + strconv.Itoa(ordinals[e.Key])
		}
		e.UnitStart, e.UnitEnd = e.Start, e.End
		e.EndLine = f.LineOf(e.End - 1)
		e.Revision = Revision(f.Text(e))
	}
}

func rawHTMLTag(name string) bool {
	switch name {
	case "iframe", "noembed", "noframes", "noscript", "plaintext",
		"script", "style", "textarea", "title", "xmp":
		return true
	}
	return false
}

func voidHTMLTag(name string) bool {
	switch name {
	case "area", "base", "br", "col", "embed", "hr", "img", "input", "link", "meta",
		"param", "source", "track", "wbr":
		return true
	}
	return false
}

// HTMLTagMatches matches a tag name or a ref key with its ordinal omitted.
// IDs are case-sensitive even though HTML tag names are case-insensitive.
func HTMLTagMatches(key, name, query string) bool {
	base, _, _ := strings.Cut(key, "@")
	return query == base || !strings.ContainsAny(query, "#@") && strings.EqualFold(name, query)
}
