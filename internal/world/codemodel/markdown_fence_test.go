package codemodel

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/text"
)

func TestMarkdownFenceIndentationMatchesCommonMark(t *testing.T) {
	type fixture struct {
		name     string
		before   []string
		heading  string
		fenceEnd int // Number of lines in the fenced block starting at line one.
	}
	cases := []fixture{
		{"four_space_indented_backticks", []string{"    ```", ""}, "# Visible", 0},
		{"tab_indented_backticks", []string{"\t```", ""}, "# Visible", 0},
		{"mixed_indented_tildes", []string{"   \t~~~", ""}, "   # Visible", 0},
		{"invalid_backtick_info", []string{"```la`ng", ""}, "# Visible", 0},
		{"four_space_closer_is_code", []string{"```text", "    ```", "# Hidden", "  ```", ""}, "# Visible", 4},
		{"tab_closer_is_code", []string{"~~~text", "\t~~~", "# Hidden", "   ~~~\t ", ""}, "# Visible", 4},
		{"opposite_short_and_suffixed_markers_stay_code", []string{"````text", "~~~~", "```", "```` text", "# Hidden", " `````\t", ""}, "# Visible", 6},
		{"tilde_fence_accepts_backticks_in_info", []string{"~~~ language`name", "# Hidden", "~~~", ""}, "# Visible", 3},
	}
	for indent := 0; indent <= 3; indent++ {
		spaces := strings.Repeat(" ", indent)
		cases = append(cases, fixture{
			name:     fmt.Sprintf("fence_and_heading_with_%d_leading_spaces", indent),
			before:   []string{spaces + "```text", "\t# Hidden", spaces + "```\t", ""},
			heading:  spaces + "# Visible",
			fenceEnd: 3,
		})
	}
	reference := goldmark.New().Parser()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			prefix := strings.Join(tc.before, "\n") + "\n"
			src := prefix + tc.heading + "\nSummary.\n"
			origin := []byte(src)
			var headings []string
			var referenceFences int
			doc := reference.Parse(text.NewReader(origin))
			err := ast.Walk(doc, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
				if entering {
					switch n := node.(type) {
					case *ast.Heading:
						headings = append(headings, string(n.Text(origin)))
					case *ast.FencedCodeBlock:
						referenceFences++
					}
				}
				return ast.WalkContinue, nil
			})
			wantFences := 0
			if tc.fenceEnd != 0 {
				wantFences = 1
			}
			if err != nil || !slices.Equal(headings, []string{"Visible"}) || referenceFences != wantFences {
				t.Fatalf("reference headings %v, fenced blocks %d, error %v", headings, referenceFences, err)
			}

			f := parseMD(t, src)
			if got := sectionKeys(f); !slices.Equal(got, headings) {
				t.Errorf("sections %v, reference %v", got, headings)
			}
			if e := f.Element("Visible"); e != nil {
				if e.Start != len(prefix) || e.StartLine != len(tc.before)+1 || f.Text(e) != tc.heading+"\nSummary." || e.Doc != "Summary." {
					t.Errorf("heading span %d at line %d, text %q, lead %q", e.Start, e.StartLine, f.Text(e), e.Doc)
				}
			}
			var blocks []Element
			for _, e := range f.Elements {
				if e.Kind == KindCodeBlock {
					blocks = append(blocks, e)
				}
			}
			if len(blocks) != referenceFences {
				t.Errorf("fenced blocks %+v, reference found %d", blocks, referenceFences)
			} else if len(blocks) == 1 {
				e := &blocks[0]
				if want := strings.Join(tc.before[:tc.fenceEnd], "\n"); e.StartLine != 1 || e.EndLine != tc.fenceEnd || f.Text(e) != want {
					t.Errorf("fence at lines %d-%d contains %q, want %q", e.StartLine, e.EndLine, f.Text(e), want)
				}
			}
			if got := MarkdownHeadingLevels(src); !slices.Equal(got, []int{1}) {
				t.Errorf("heading levels %v, want [1]", got)
			}
			want := prefix + strings.Replace(tc.heading, "# Visible", "## Visible", 1) + "\nSummary.\n"
			got, shift, err := RelevelMarkdown(src, 2)
			if err != nil || shift != 1 || got != want {
				t.Errorf("relevel = %q, %d, %v, want %q, 1, nil", got, shift, err, want)
			}
		})
	}
}
