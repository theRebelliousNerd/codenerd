package codemodel

import (
	"fmt"
	"html"
	"strings"
)

// parseVue recognizes explicitly bounded SFC blocks. Only template contents
// use markup nesting; the Vue SFC tokenizer treats other root blocks and
// non-HTML templates as raw text.
func parseVue(path, raw string, structure bool) *File {
	f := newFile(path, LangVue, Normalize(raw))
	if structure && f.Source != raw {
		f.compiledSource = newCompiledFingerprintSource(raw)
	}
	f.Parsed = true
	s := f.Source
	var stack []vueTag
	var top vueTag
	counts := make(map[string]int)
	inXML := false
	for pos := 0; pos < len(s); {
		var tag vueTag
		if len(stack) > 0 && stack[len(stack)-1].rawName != "" {
			current := stack[len(stack)-1]
			tag = vueRawEnd(s, pos, current)
			if tag.end == 0 {
				f.vueDiagnostic(current.start, "missing Vue block closing tag")
				return f
			}
		} else {
			current := vueTag{}
			if len(stack) > 0 {
				current = stack[len(stack)-1]
			}
			tag = vueNextTag(s, pos, current.pre)
			if tag.end == 0 {
				if tag.start < len(s) {
					f.vueDiagnostic(tag.start, "unterminated Vue markup")
				} else if len(stack) > 0 {
					f.vueDiagnostic(current.start, "missing Vue block closing tag")
				}
				return f
			}
		}
		pos = tag.end
		if tag.closing {
			match := len(stack) - 1
			for match >= 0 && !strings.EqualFold(stack[match].name, tag.name) {
				match--
			}
			if match < 0 {
				if !vueVoid(tag.name) {
					f.vueDiagnostic(tag.start, "unmatched Vue closing tag")
					if len(f.Errors) == maxVueDiagnostics {
						return f
					}
				}
				continue
			}
			if match < len(stack)-1 {
				f.vueDiagnostic(stack[len(stack)-1].start, "unclosed Vue template element")
			}
			stack = stack[:match]
			if len(stack) == 0 {
				inXML = false
				f.addVueBlock(top, pos, counts)
			} else if stack[len(stack)-1].ns == vueHTML {
				inXML = false
			}
			continue
		}
		if len(stack) == 0 {
			top = tag
			if tag.name != "template" || tag.rawTemplate {
				tag.rawName = tag.name
			}
		} else {
			parent := stack[len(stack)-1]
			tag.pre = tag.pre || parent.pre
			tag.ns = vueNamespace(tag, parent)
			if !inXML {
				tag.rawName, tag.interpolate = vueNestedRaw(tag.name)
				tag.interpolate = tag.interpolate && !tag.pre
			}
		}
		if tag.selfClosing || vueVoid(tag.name) {
			if len(stack) == 0 {
				f.addVueBlock(top, pos, counts)
			}
		} else {
			stack = append(stack, tag)
			inXML = inXML || tag.ns != vueHTML
		}
	}
	if len(stack) > 0 {
		f.vueDiagnostic(stack[0].start, "missing Vue block closing tag")
	}
	return f
}

const (
	vueHTML = iota
	vueSVG
	vueMathML
)

const maxVueDiagnostics = 64

type vueTag struct {
	name, rawName                            string
	start, end, ns                           int
	closing, selfClosing, setup, scoped, pre bool
	rawTemplate, interpolate, htmlEncoding   bool
}

// The SFC parser switches tokenizer states for special tags before resolving
// their namespace. The first two letters of the special spellings are
// recognized as lowercase, with the remaining letters compared caselessly.
func vueNestedRaw(name string) (rawName string, interpolate bool) {
	if len(name) < 2 {
		return "", false
	}
	switch lower := strings.ToLower(name); {
	case (lower == "script" || lower == "style") && name[:2] == lower[:2]:
		return lower, false
	case (lower == "title" || lower == "textarea") && name[:2] == lower[:2]:
		return lower, true
	}
	return "", false
}

func vueNamespace(tag, parent vueTag) int {
	ns := parent.ns
	switch parent.ns {
	case vueSVG:
		switch parent.name {
		case "foreignObject", "desc", "title":
			ns = vueHTML
		}
	case vueMathML:
		switch parent.name {
		case "annotation-xml":
			if tag.name == "svg" {
				return vueSVG
			}
			if parent.htmlEncoding {
				ns = vueHTML
			}
		case "mi", "mo", "mn", "ms", "mtext":
			if tag.name != "mglyph" && tag.name != "malignmark" {
				ns = vueHTML
			}
		}
	}
	if ns == vueHTML {
		switch tag.name {
		case "svg":
			return vueSVG
		case "math":
			return vueMathML
		}
	}
	return ns
}

func vueNextTag(s string, pos int, pre bool) vueTag {
	for i := pos; i < len(s); i++ {
		start := i
		var skip string
		switch {
		case s[i] == '{' && !pre && strings.HasPrefix(s[i:], "{{"):
			i += 2
			skip = "}}"
		case s[i] != '<':
			continue
		case strings.HasPrefix(s[i:], "<!--"):
			i += 4
			skip = "-->"
		case strings.HasPrefix(s[i:], "<![CDATA["):
			i += 9
			skip = "]]>"
		case strings.HasPrefix(s[i:], "<!") || strings.HasPrefix(s[i:], "<?"):
			i += 2
			skip = ">"
		default:
			i++
			closing := i < len(s) && s[i] == '/'
			if closing {
				i = vueSkipSpace(s, i+1)
			}
			if i < len(s) && (s[i]|32) >= 'a' && (s[i]|32) <= 'z' {
				return vueReadTag(s, start, i, closing)
			}
			if !closing {
				i = start
				continue
			}
			skip = ">"
		}
		offset := strings.Index(s[i:], skip)
		if offset < 0 {
			return vueTag{start: start}
		}
		i += offset + len(skip) - 1
	}
	return vueTag{start: len(s)}
}

func vueReadTag(s string, start, i int, closing bool) vueTag {
	first := i
	for i < len(s) && !vueSpace(s[i]) && (closing || s[i] != '/') && s[i] != '>' {
		i++
	}
	tag := vueTag{start: start, name: s[first:i], closing: closing}
	if closing {
		if offset := strings.IndexByte(s[i:], '>'); offset >= 0 {
			tag.end = i + offset + 1
		}
		return tag
	}
	for i = vueSkipSpace(s, i); i < len(s); i = vueSkipSpace(s, i) {
		if s[i] == '/' {
			i = vueSkipSpace(s, i+1)
			if i < len(s) && s[i] == '>' {
				tag.selfClosing = true
			}
			continue
		}
		if s[i] == '>' {
			tag.end = i + 1
			break
		}
		first = i
		for i < len(s) && !vueSpace(s[i]) && !strings.ContainsRune("=/><", rune(s[i])) {
			i++
		}
		if first == i {
			// The opener contains malformed attribute syntax.
			return tag
		}
		name := s[first:i]
		i = vueSkipSpace(s, i)
		var value string
		if i < len(s) && s[i] == '=' {
			i = vueSkipSpace(s, i+1)
			if i == len(s) {
				return tag
			}
			if quote := s[i]; quote == '"' || quote == '\'' {
				i++
				offset := strings.IndexByte(s[i:], quote)
				if offset < 0 {
					return tag
				}
				value = s[i : i+offset]
				i += offset + 1
			} else {
				first = i
				for i < len(s) && !vueSpace(s[i]) && s[i] != '>' {
					i++
				}
				value = s[first:i]
			}
		}
		switch name {
		case "setup":
			tag.setup = true
		case "scoped":
			tag.scoped = true
		case "lang":
			if lang := html.UnescapeString(value); lang != "" && lang != "html" {
				tag.rawTemplate = true
			}
		case "encoding":
			encoding := html.UnescapeString(value)
			tag.htmlEncoding = tag.htmlEncoding || encoding == "text/html" || encoding == "application/xhtml+xml"
		case "v-pre":
			tag.pre = true
		}
	}
	return tag
}

func vueRawEnd(s string, pos int, open vueTag) vueTag {
	for _, r := range open.rawName {
		if r > 255 || r|32 != r {
			// The SFC root raw-text state compares folded input against
			// the literal, byte-sized case of the authored opening name.
			return vueTag{}
		}
	}
	needle := "</" + open.rawName
	for start := pos; start < len(s); start++ {
		if open.interpolate && s[start] == '{' && strings.HasPrefix(s[start:], "{{") {
			offset := strings.Index(s[start+2:], "}}")
			if offset < 0 {
				break
			}
			start += offset + 3
			continue
		}
		if s[start] != '<' {
			continue
		}
		after := start + len(needle)
		if after < len(s) && (s[after] == '>' || vueSpace(s[after])) &&
			strings.EqualFold(s[start:after], needle) {
			return vueReadTag(s, start, start+2, true)
		}
	}
	return vueTag{}
}

func vueVoid(name string) bool {
	switch name {
	case "area", "base", "br", "col", "embed", "hr", "img", "input", "link", "meta", "param", "source", "track", "wbr":
		return true
	}
	return false
}

func vueSkipSpace(s string, i int) int {
	for i < len(s) && vueSpace(s[i]) {
		i++
	}
	return i
}

func vueSpace(c byte) bool {
	return c == ' ' || c == '\n' || c == '\t' || c == '\f' || c == '\r'
}

func (f *File) addVueBlock(tag vueTag, end int, counts map[string]int) {
	name := tag.name
	var kind Kind
	switch name {
	case "template":
		kind = KindVueTemplate
	case "script":
		kind = KindVueScript
		if tag.setup {
			name = "script_setup"
		}
	case "style":
		kind = KindVueStyle
		if tag.scoped {
			name = "style_scoped"
		}
	default:
		return
	}
	counts[name]++
	if counts[name] == 2 {
		for i := range f.Elements {
			if f.Elements[i].Key == name {
				f.Elements[i].Key += "#1"
				break
			}
		}
	}
	key := name
	if counts[name] > 1 {
		key = fmt.Sprintf("%s#%d", name, counts[name])
	}
	line := f.LineOf(tag.start)
	f.Elements = append(f.Elements, Element{
		Key: key, Name: name, Kind: kind,
		Start: tag.start, End: end, UnitStart: tag.start, UnitEnd: end,
		StartLine: line, DeclLine: line, EndLine: f.LineOf(end - 1),
		Signature: f.Source[tag.start:tag.end], Revision: Revision(f.Source[tag.start:end]),
	})
}

func (f *File) vueDiagnostic(offset int, msg string) {
	f.Parsed = false
	if f.Err == nil {
		f.Err = fmt.Errorf("%s", msg)
	}
	if len(f.Errors) < maxVueDiagnostics {
		line := f.LineOf(offset)
		f.Errors = append(f.Errors, SyntaxError{Line: line, Column: offset - f.LineStart(line) + 1, Msg: msg})
	}
}
