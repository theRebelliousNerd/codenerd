package observation

import (
	"fmt"
	"strings"
	"testing"

	"codenerd/internal/retain"
)

func TestFilteredSearchPageKeepsOrderAndIndependentContents(t *testing.T) {
	t.Parallel()
	codec := NewCodeSearch(retain.DefaultConfig())
	search := Search{Query: "needle", Truncated: true, Match: []Match{
		{File: "other.txt", Line: 1, Text: "needle O"},
		{File: "target.txt", Line: 1, Text: "needle A"},
		{File: "other.txt", Line: 2, Text: "needle P"},
		{File: "target.txt", Line: 2, Text: "needle B"},
		{File: "target.txt", Line: 3, Text: "needle C"},
	}}
	handle := codec.Encode(search, fixedReader(map[string]string{
		"target.txt": "needle A\nneedle B\nneedle C",
		"other.txt":  "needle O\nneedle P",
	}), Limits{}).Handle
	for _, tc := range []struct {
		window              Window
		total, offset, next int
		want                string
	}{
		{Window{File: "target.txt", Offset: 1, Limit: 1}, 3, 1, 2, "needle B"},
		{Window{File: "target.txt", Offset: 2, Limit: 9}, 3, 2, 0, "needle C"},
		{Window{File: "target.txt", Offset: 14, Limit: 1}, 3, 3, 0, ""},
		{Window{File: "missing.txt"}, 0, 0, 0, ""},
		{Window{File: "target.txt", Offset: 1, Limit: 1}, 3, 1, 2, "needle B"},
		{Window{File: "other.txt", Limit: 1}, 2, 0, 1, "needle O"},
	} {
		page, err := codec.Hydrate(handle, tc.window)
		if err != nil || page.Total != tc.total || page.Offset != tc.offset || page.NextOffset != tc.next || !page.Truncated {
			t.Fatalf("window %+v returned %+v, %v", tc.window, page, err)
		}
		if tc.want == "" {
			if len(page.Match) != 0 {
				t.Fatalf("window %+v returned unexpected matches %+v", tc.window, page.Match)
			}
			continue
		}
		if len(page.Match) != 1 || page.Match[0].Text != tc.want {
			t.Fatalf("window %+v returned %+v, want %q", tc.window, page.Match, tc.want)
		}
		page.Match[0].Text = "changed by caller"
	}
}

func BenchmarkHydrateSearchFilePage(b *testing.B) {
	for _, count := range []int{100, 4096} {
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			const text = "retained needle"
			const target = "target.txt"
			const other = "other.txt"
			search := Search{Query: "needle", Match: make([]Match, 0, count)}
			targetLines := 0
			for i := 0; i < count; i++ {
				file := other
				line := i + 1 - targetLines
				if i%4 == 0 {
					file = target
					targetLines++
					line = targetLines
				}
				search.Match = append(search.Match, Match{File: file, Line: line, Text: text})
			}
			codec := NewCodeSearch(retain.DefaultConfig())
			handle := codec.Encode(search, fixedReader(map[string]string{
				target: strings.Repeat(text+"\n", targetLines),
				other:  strings.Repeat(text+"\n", count-targetLines),
			}), Limits{}).Handle
			window := Window{File: target, Offset: targetLines / 2, Limit: 1}
			b.ReportAllocs()
			for b.Loop() {
				page, err := codec.Hydrate(handle, window)
				if err != nil || page.Total != targetLines || len(page.Match) != 1 || page.Match[0].Line != window.Offset+1 {
					b.Fatalf("unexpected result %+v, %v", page, err)
				}
			}
		})
	}
}
