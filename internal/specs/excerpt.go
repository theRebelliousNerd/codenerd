package specs

import (
	"regexp"
	"strings"

	"codenerd/internal/world/codemodel"
)

var setextUnderline = regexp.MustCompile(`^ {0,3}(=+|-+)[ \t]*$`)

// SectionText returns the prose a section owns, without its heading and
// without the sections nested in it, whitespace folded to single spaces: what
// a reader of the section would be told before the next heading. key is the
// section's key in src. ok is false when src has no such section.
func SectionText(path, src, key string) (text string, ok bool) {
	model := codemodel.ParseMarkdown(path, src)
	index := -1
	for i := range model.Elements {
		if e := &model.Elements[i]; e.Kind == codemodel.KindSection && e.Key == key {
			index = i
		}
	}
	if index < 0 {
		return "", false
	}
	end, next := ownEnd(model.Elements, index)
	var parts []string
	walkOwnSpans(model.Elements[index+1:next], model.Elements[index].Start, end, func(start, end int) {
		parts = append(parts, model.Source[start:end])
	})
	return strings.Join(strings.Fields(dropHeading(strings.Join(parts, "\n"))), " "), true
}

// dropHeading removes the heading construct from the start of a section's
// text: an ATX heading is one line, a setext heading is its text and an
// underline.
func dropHeading(text string) string {
	lines := strings.Split(text, "\n")
	if len(lines) >= 2 && setextUnderline.MatchString(lines[1]) {
		lines = lines[2:]
	} else if len(lines) >= 1 {
		lines = lines[1:]
	}
	return strings.Join(lines, "\n")
}
