package specs

import (
	"regexp"
	"strings"

	"codenerd/internal/docdecl"
	"codenerd/internal/world/codemodel"
)

// RawCite is a citation read from a section, before it is resolved against
// the code. Reading it needs only the document, so a scan is cached per
// document and resolved again whenever the code changes.
type RawCite struct {
	// Section is the key of the section holding the citation.
	Section string
	// Path is the workspace path the citation names, "" for a bare symbol.
	Path string
	// Symbol is the symbol it names, "" for a file-level citation.
	Symbol string
	// Relation and Source say which edge the citation makes.
	Relation Relation
	Source   Source
	// Raw is the citation as written.
	Raw string
	// Explicit marks a citation the author addressed: a path alone, a
	// "path#Symbol" or "path:Symbol" spelling, or an annotation. A backticked
	// symbol that only sits next to a path is not explicit: it may be a
	// standard-library selector or plain prose, so it is stale only when it is
	// a bare name.
	Explicit bool
}

// DocScan is what one Markdown document says about code.
type DocScan struct {
	// Path is the document's workspace path.
	Path string
	// Model is the document's section model, with its source released: it is
	// held to resolve a heading path, not to read text.
	Model    *codemodel.File
	Sections []Section
	Cites    []RawCite
}

// ScanDoc reads one Markdown document: its sections, and the code each cites.
// The lexer fixes which roots a path may start at.
func ScanDoc(path, src string, lex *docdecl.Lexer) *DocScan {
	model := codemodel.ParseMarkdown(path, src)
	scan := &DocScan{Path: path}
	text := model.Source
	for i := 0; i < len(model.Elements); {
		e := &model.Elements[i]
		if e.Kind != codemodel.KindSection {
			i++
			continue
		}
		end, next := ownEnd(model.Elements, i)
		// Examples are part of what the section says. Citation scanning
		// visits only the prose intervals between fenced examples.
		scan.Sections = append(scan.Sections, Section{
			Ref: path + ":" + e.Key, File: path, Key: e.Key, Heading: e.Name,
			Level: e.Level, Revision: e.Revision,
			Fingerprint: codemodel.Fingerprint(codemodel.LangMarkdown, dropHeading(text[e.Start:end])),
		})
		walkOwnSpans(model.Elements[i+1:next], e.Start, end, func(start, end int) {
			scan.scanSpan(e.Key, text[start:end], lex)
		})
		i = next
	}
	model.Source = ""
	scan.Model = model
	return scan
}

// ownEnd returns where the section's own text stops and the index of the
// next heading. Markdown elements are ordered by their source starts.
func ownEnd(elements []codemodel.Element, index int) (end, next int) {
	end = elements[index].End
	for next = index + 1; next < len(elements); next++ {
		if e := &elements[next]; e.Kind == codemodel.KindSection {
			return min(end, e.Start), next
		}
	}
	return end, next
}

// walkOwnSpans visits the prose between ordered, nonoverlapping fences in
// a section. Elements includes only those between the section and its next
// heading, and only fences wholly inside the section's range are excluded.
func walkOwnSpans(elements []codemodel.Element, start, end int, visit func(int, int)) {
	cursor := start
	for i := range elements {
		block := &elements[i]
		if block.Kind != codemodel.KindCodeBlock || block.Start < start || block.End > end {
			continue
		}
		if cursor < block.Start {
			visit(cursor, block.Start)
		}
		cursor = block.End
	}
	if cursor < end {
		visit(cursor, end)
	}
}

var (
	htmlComment    = regexp.MustCompile(`<!--(.*?)-->`)
	implementsNote = regexp.MustCompile(`(?i)^\s*implements:\s*(.+?)\s*$`)
	// A selector after a path: ":Symbol", ":Recv.Method", ":decl:pred/2".
	colonSelector = regexp.MustCompile(`^:((?:decl|rule|fact|query):[A-Za-z_][A-Za-z0-9_]*(?:/[0-9]+)?|[A-Za-z_][A-Za-z0-9_]*(?:\.[A-Za-z_][A-Za-z0-9_]*)*)`)
)

// scanSpan reads the citations in one stretch of a section's own text.
func (d *DocScan) scanSpan(section, text string, lex *docdecl.Lexer) {
	for _, line := range docdecl.SplitLines(text) {
		line = d.takeAnnotations(section, line)
		// A path has a slash and a symbol a backtick; most prose has neither,
		// and the lexer's expressions are the cost of a scan.
		if !strings.ContainsAny(line, "/`") {
			continue
		}
		var paths []docdecl.PathHit
		if strings.Contains(line, "/") {
			paths = lex.Paths(line)
		}
		syms := docdecl.Symbols(line)
		bound, unbound := docdecl.Bind(line, paths, syms)
		for i, p := range paths {
			selectors := d.pathSelectors(line, p, bound[i])
			if len(selectors) == 0 {
				d.cite(section, p.Rel, "", p.Raw, true)
				continue
			}
			for _, sel := range selectors {
				d.cite(section, p.Rel, sel.sym, p.Raw, sel.explicit)
			}
		}
		for _, s := range unbound {
			if docdecl.CodeShaped(s.Sym) {
				d.cite(section, "", s.Sym, "`"+s.Sym+"`", false)
			}
		}
	}
}

// pathSelectors are the symbols a path citation names: the `#Symbol` or
// `:Symbol` written on it, and the backticked symbols bound to it.
func (d *DocScan) pathSelectors(line string, p docdecl.PathHit, bound []docdecl.SymHit) []selector {
	var out []selector
	seen := map[string]bool{}
	add := func(s string, explicit bool) {
		if s != "" && !seen[s] && !docdecl.FileShapedSymbol(s) {
			seen[s] = true
			out = append(out, selector{s, explicit})
		}
	}
	add(p.Hash, true)
	if p.Hash == "" && len(p.Lines) == 0 {
		if m := colonSelector.FindStringSubmatch(line[p.End:]); m != nil {
			add(m[1], true)
		}
	}
	for _, s := range bound {
		add(s.Sym, false)
	}
	return out
}

type selector struct {
	sym      string
	explicit bool
}

// takeAnnotations reads and removes the HTML comments of a line. An
// "implements:" comment is an explicit link; any other comment is not prose
// and must not be read as citations.
func (d *DocScan) takeAnnotations(section, line string) string {
	if !strings.Contains(line, "<!--") {
		return line
	}
	return htmlComment.ReplaceAllStringFunc(line, func(c string) string {
		inner := htmlComment.FindStringSubmatch(c)[1]
		if m := implementsNote.FindStringSubmatch(inner); m != nil {
			for _, target := range strings.Split(m[1], ",") {
				target = strings.TrimSpace(target)
				if target == "" {
					continue
				}
				path, sym := splitTarget(target)
				d.Cites = append(d.Cites, RawCite{Section: section, Path: path, Symbol: sym,
					Relation: RelImplements, Source: SrcAnnotation, Raw: target, Explicit: true})
			}
		}
		return strings.Repeat(" ", len(c))
	})
}

// splitTarget reads an annotation target: "path", "path:Symbol",
// "path#Symbol", or a bare symbol.
func splitTarget(target string) (path, sym string) {
	target = strings.Trim(target, "`")
	hash := strings.IndexByte(target, '#')
	// The symbol may itself contain '#' (HTML IDs and repeated CSS rules).
	if p, key, ok := splitCodePath(target); ok && (hash < 0 || len(p) < hash) {
		return p, key
	}
	if hash > 0 && strings.Contains(target[:hash], ".") {
		return target[:hash], strings.TrimSpace(target[hash+1:])
	}
	if strings.Contains(target, "/") && strings.Contains(target, ".") && !predArity.MatchString(target) {
		return target, ""
	}
	return "", target
}

// splitCodePath splits "path/to/file.ext:Key", where the path ends in a code
// extension. The earliest extension wins: a Mangle key may itself read "a:b".
func splitCodePath(s string) (path, key string, ok bool) {
	for i := range s {
		if i > 0 && s[i] == ':' && codemodel.LanguageOf(s[:i]) != "" {
			return s[:i], s[i+1:], true
		}
	}
	return "", "", false
}

// CodeLexer is the path lexer for citing code: paths that start at one of the
// workspace's top-level directories and end in a modeled code file.
func CodeLexer(roots []string) *docdecl.Lexer {
	return docdecl.NewFilteredPathLexer(roots, func(path string) bool {
		return codemodel.LanguageOf(path) != ""
	})
}

func (d *DocScan) cite(section, path, sym, raw string, explicit bool) {
	d.Cites = append(d.Cites, RawCite{Section: section, Path: path, Symbol: sym,
		Relation: RelCites, Source: SrcDocCitation, Raw: raw, Explicit: explicit})
}
