package codemodel

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/cstrlcs/forma"
	"github.com/cstrlcs/forma/astro"
)

const (
	KindAstroElement     Kind = "astro_element"
	KindAstroFrontmatter Kind = "astro_frontmatter"
)

// parseAstro treats diagnostics from the strict source parser as a coverage
// gap. Its recovered nodes can cross the end of a broken source construct.
func parseAstro(path, raw string, structure bool) *File {
	f := newFile(path, LangAstro, Normalize(raw))
	if structure && f.Source != raw {
		f.compiledSource = newCompiledFingerprintSource(raw)
	}
	document := forma.Parse(f.Source, astro.Dialect())
	for _, diagnostic := range document.Errors {
		f.addAstroDiagnostic(diagnostic.Start, string(diagnostic.Code))
	}
	if len(f.Errors) != 0 {
		return f
	}
	if !f.walkAstro(document.Roots) {
		f.Elements = nil
		return f
	}

	counts := make(map[string]int)
	for _, e := range f.Elements {
		counts[e.Key]++
	}
	ordinals := make(map[string]int)
	for i := range f.Elements {
		e := &f.Elements[i]
		if counts[e.Key] > 1 {
			ordinals[e.Key]++
			e.Key += "#" + strconv.Itoa(ordinals[e.Key])
		}
	}
	f.Parsed = true
	return f
}

func (f *File) walkAstro(nodes []forma.Node) bool {
	for _, node := range nodes {
		switch n := node.(type) {
		case *forma.Frontmatter:
			fence := forma.Span{Start: n.Start, End: n.Start + len("---")}
			if !f.addAstroRegion(KindAstroFrontmatter, "frontmatter", "frontmatter", n.Span, fence, fence.End) {
				return false
			}
		case *forma.Element:
			if n.EndTag == nil && n.End != n.OpenEnd || n.EndTag != nil && n.End != n.EndTag.End {
				f.addAstroDiagnostic(n.Start, "region has no complete written boundary")
				return false
			}
			key := "element." + url.QueryEscape(n.Name)
			if !f.addAstroRegion(KindAstroElement, key, n.Name, n.Span, n.NameSpan, n.OpenEnd) ||
				!f.walkAstro(n.Children) {
				return false
			}
		case *forma.Expression:
			if !f.walkAstro(n.Children) {
				return false
			}
		}
	}
	return true
}

func (f *File) addAstroDiagnostic(offset int, message string) {
	offset = min(max(offset, 0), len(f.Source))
	line := f.LineOf(offset)
	column := offset - f.LineStart(line) + 1
	f.Errors = append(f.Errors, SyntaxError{Line: line, Column: column, Msg: message})
	if f.Err == nil {
		f.Err = fmt.Errorf("Astro source structure withheld at %d:%d: %s", line, column, message)
	}
}

func (f *File) addAstroRegion(kind Kind, key, name string, span, nameSpan forma.Span, openEnd int) bool {
	if span.Start < 0 || span.Start > nameSpan.Start || nameSpan.Start >= nameSpan.End ||
		nameSpan.End > openEnd || openEnd > span.End || span.End > len(f.Source) {
		f.addAstroDiagnostic(span.Start, "invalid source region range")
		return false
	}
	f.Elements = append(f.Elements, Element{
		Key: key, Kind: kind, Name: name,
		Start: span.Start, End: span.End, UnitStart: span.Start, UnitEnd: span.End,
		NameStart: nameSpan.Start, NameEnd: nameSpan.End,
		StartLine: f.LineOf(span.Start), EndLine: f.LineOf(span.End - 1),
		DeclLine:  f.LineOf(nameSpan.Start),
		Signature: strings.ReplaceAll(f.Source[span.Start:openEnd], "\n", " "),
		Revision:  Revision(f.Source[span.Start:span.End]),
	})
	return true
}
