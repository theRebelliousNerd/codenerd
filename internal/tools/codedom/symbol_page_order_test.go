package codedom_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestRegisteredSymbolPagesKeepSameLineSourceOrder(t *testing.T) {
	fixture := make(map[string]string)
	var want []string
	for file := range 8 {
		path := fmt.Sprintf("src/page%d.html", file)
		var src strings.Builder
		for i := range 24 {
			// Deliberately invert identifier order within each source line.
			id := fmt.Sprintf("x%02d", 23-i)
			fmt.Fprintf(&src, "<i id=%s></i>", id)
			want = append(want, path+":i#"+id)
		}
		fixture[path] = src.String()
	}
	reg, _ := structWorkspace(t, fixture)
	args := map[string]any{"pattern": "^i$"}
	var got []string
	for page := 0; page <= len(want); page++ {
		out := run(t, reg, "find_symbol", args)
		for line := range strings.SplitSeq(out, "\n") {
			if _, row, ok := strings.Cut(line, "  html_element  "); ok {
				ref, _, _ := strings.Cut(row, "  rev ")
				got = append(got, ref)
			}
		}
		if !strings.Contains(out, `cursor="`) {
			break
		}
		args["cursor"] = continuation(t, out)
	}
	if !slices.Equal(got, want) {
		for i := range min(len(got), len(want)) {
			if got[i] != want[i] {
				t.Fatalf("row %d across pages: got %q, want %q", i, got[i], want[i])
			}
		}
		t.Fatalf("received %d indexed rows, want %d", len(got), len(want))
	}
}
