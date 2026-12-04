package codemodel

import (
	"net/url"
	"strconv"
	"strings"

	sitter "github.com/smacker/go-tree-sitter"
)

type cssRule struct {
	node, body *sitter.Node
	kind       Kind
	start, end int
}

func writtenCSSRule(node *sitter.Node, source string) cssRule {
	rule := cssRule{node: node, start: int(node.StartByte())}
	switch node.Type() {
	case "rule_set":
		selectors := cssChild(node, "selectors")
		if selectors == nil || selectors.HasError() {
			return cssRule{}
		}
		rule.kind = KindCSSRule
		rule.start, rule.end = int(selectors.StartByte()), int(selectors.EndByte())
	case "keyframe_block":
		rule.kind = KindCSSRule
	case "at_rule", "media_statement", "supports_statement", "keyframes_statement",
		"charset_statement", "import_statement", "namespace_statement":
		rule.kind = KindCSSAtRule
	default:
		return cssRule{}
	}
	rule.body = cssChild(node, "block")
	if node.Type() == "keyframes_statement" {
		rule.body = cssChild(node, "keyframe_block_list")
	}
	if rule.end == 0 {
		rule.end = int(node.EndByte())
		if rule.body != nil {
			rule.end = int(rule.body.StartByte())
		} else if rule.end > rule.start && source[rule.end-1] == ';' {
			rule.end--
		}
		rule.end = rule.start + len(strings.TrimRight(source[rule.start:rule.end], " \t\n\f"))
	}
	// Report a rule as a source element only if complete. A complete child
	// can still be read when another rule in the same block is malformed.
	if rule.start >= rule.end {
		return cssRule{}
	}
	return rule
}

func collectCSSRules(f *File, container *sitter.Node, owner string) {
	var rules []cssRule
	counts := make(map[string]int)
	for i := 0; i < int(container.NamedChildCount()); i++ {
		rule := writtenCSSRule(container.NamedChild(i), f.Source)
		if rule.kind != "" {
			rules = append(rules, rule)
			counts[f.Source[rule.start:rule.end]]++
		}
	}
	occurrences := make(map[string]int)
	for _, rule := range rules {
		name := f.Source[rule.start:rule.end]
		// Escape each segment so selector punctuation cannot collide with
		// the scope separator or an occurrence suffix.
		key := url.QueryEscape(name)
		if counts[name] > 1 {
			occurrences[name]++
			key += "#" + strconv.Itoa(occurrences[name])
		}
		if owner != "" {
			key = owner + "/" + key
		}
		if !rule.node.HasError() {
			start, end := int(rule.node.StartByte()), int(rule.node.EndByte())
			f.Elements = append(f.Elements, Element{
				Key: "rule/" + key, Name: name, Receiver: owner, Kind: rule.kind,
				Signature: strings.ReplaceAll(name, "\n", "\\n"),
				Start:     start, End: end, UnitStart: start, UnitEnd: end,
				NameStart: rule.start, NameEnd: rule.end, DeclLine: f.LineOf(rule.start),
				StartLine: f.LineOf(start), EndLine: f.LineOf(end - 1),
				Revision: Revision(f.Source[start:end]),
			})
			if f.Parsed {
				if span, ok := cssDeclarationBlock(rule); ok {
					if f.cssDeclarationBlocks == nil {
						f.cssDeclarationBlocks = make(map[int]sourceBlockSpan)
					}
					f.cssDeclarationBlocks[start] = span
				}
			}
		}
		if rule.body != nil {
			collectCSSRules(f, rule.body, key)
		}
	}
}

func cssChild(node *sitter.Node, kind string) *sitter.Node {
	for i := 0; i < int(node.NamedChildCount()); i++ {
		child := node.NamedChild(i)
		if child.Type() == kind {
			return child
		}
	}
	return nil
}

// cssDeclarationBlock proves the original delimiters and excludes constructs
// that may own another rule, even when the tree parses them successfully.
func cssDeclarationBlock(rule cssRule) (sourceBlockSpan, bool) {
	block := rule.body
	if block == nil || rule.node.Type() != "rule_set" || block.HasError() || block.EndByte() != rule.node.EndByte() {
		return sourceBlockSpan{}, false
	}
	last := int(block.ChildCount()) - 1
	if last < 1 {
		return sourceBlockSpan{}, false
	}
	opening, closing := block.Child(0), block.Child(last)
	if opening.Type() != "{" || closing.Type() != "}" || opening.IsMissing() || closing.IsMissing() ||
		opening.StartByte() != block.StartByte() || opening.EndByte() != block.StartByte()+1 ||
		closing.EndByte() != block.EndByte() || closing.StartByte()+1 != block.EndByte() {
		return sourceBlockSpan{}, false
	}
	for i := 1; i < last; i++ {
		switch block.Child(i).Type() {
		case "declaration", "comment":
		default:
			return sourceBlockSpan{}, false
		}
	}
	return sourceBlockSpan{start: int(block.StartByte()), end: int(block.EndByte())}, true
}
