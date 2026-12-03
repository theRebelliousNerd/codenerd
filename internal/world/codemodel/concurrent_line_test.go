package codemodel

import (
	"strings"
	"sync"
	"testing"
)

func TestParsedCommentOnlyFileConcurrentLineReads(t *testing.T) {
	const lines = 4096
	const sourceLine = "# héllo\n"
	f := ParseMangle("comments.mg", strings.Repeat(sourceLine, lines))
	if !f.Parsed || len(f.Elements) != 0 {
		t.Fatalf("expected accepted comment-only file, got parsed=%v, %d elements, error=%v", f.Parsed, len(f.Elements), f.Err)
	}

	var wg sync.WaitGroup
	start := make(chan struct{})
	for range 24 {
		wg.Go(func() {
			<-start
			if got := f.LineCount(); got != lines {
				t.Errorf("LineCount = %d, want %d", got, lines)
			}
			if got := f.LineOf(len(sourceLine) * (lines - 1)); got != lines {
				t.Errorf("LineOf final line = %d, want %d", got, lines)
			}
			if got := f.LineStart(lines); got != len(sourceLine)*(lines-1) {
				t.Errorf("LineStart at final line = %d, want %d", got, len(sourceLine)*(lines-1))
			}
			if got := f.LineText(lines, lines); got != strings.TrimSuffix(sourceLine, "\n") {
				t.Errorf("LineText at final line = %q", got)
			}
		})
	}
	close(start)
	wg.Wait()
}

func TestFileLineLookupsMatchForIndexAndLiteral(t *testing.T) {
	for _, source := range []string{"", "\n", "\n\n", "λ\nx", "λ\nx\n", "a\n\nb\n"} {
		parsed := ParseMarkdown("test.md", source)
		copied := *parsed
		literal := File{Source: parsed.Source}
		if got, want := literal.LineCount(), copied.LineCount(); got != want {
			t.Errorf("%q literal LineCount = %d, want %d", source, got, want)
		}
		for off := -1; off <= len(source)+1; off++ {
			if got, want := literal.LineOf(off), copied.LineOf(off); got != want {
				t.Errorf("%q literal LineOf(%d) = %d, want %d", source, off, got, want)
			}
		}
		for line := 0; line <= copied.LineCount()+1; line++ {
			if got, want := literal.LineStart(line), copied.LineStart(line); got != want {
				t.Errorf("%q literal LineStart(%d) = %d, want %d", source, line, got, want)
			}
			if got, want := literal.LineText(line, line), copied.LineText(line, line); got != want {
				t.Errorf("%q literal LineText(%d, %d) = %q, want %q", source, line, line, got, want)
			}
		}
	}
}
