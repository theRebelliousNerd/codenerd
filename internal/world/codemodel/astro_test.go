package codemodel

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAstroExactAuthoredSpans(t *testing.T) {
	data, err := os.ReadFile("testdata/astro/Fixture.astro")
	require.NoError(t, err)
	source := Normalize(string(data))
	for _, lineEnding := range []struct{ name, separator string }{{"LF", "\n"}, {"CRLF", "\r\n"}} {
		t.Run(lineEnding.name, func(t *testing.T) {
			raw := strings.ReplaceAll(source, "\n", lineEnding.separator)
			f, ok := ParseRootForStructure("Fixture.ASTRO", "", "", raw)
			require.True(t, ok)
			require.True(t, f.Parsed, "%v", f.Errors)
			expected := []struct{ key, span string }{
				{"frontmatter", source[:strings.Index(source, "\n<!--")]},
				{"element.section", strings.TrimSuffix(source[strings.Index(source, "<section"):], "\n")},
				{"element.header", "<header>café</header>"},
				{"element.Widget", "<Widget count={count} />"},
				{"element.p#1", "<p>One</p>"},
				{"element.p#2", "<p>Two</p>"},
				{"element.input", "<input type=\"text\">"},
				{"element.br", "<br>"},
				{"element.span", "<span>{count}</span>"},
				{"element.style", "<style>.main { display: grid }</style>"},
				{"element.script", "<script>const raw = '<ghost>';</script>"},
			}
			require.Len(t, f.Elements, len(expected))
			for i, want := range expected {
				e := &f.Elements[i]
				require.Equal(t, want.key, e.Key)
				require.Equal(t, want.span, f.Text(e))
				require.Equal(t, Revision(want.span), e.Revision)
				rawSpan := strings.ReplaceAll(want.span, "\n", lineEnding.separator)
				require.Equal(t, Fingerprint(LangAstro, rawSpan), f.StructureFingerprint(e))
			}
			require.Equal(t, KindAstroFrontmatter, f.Elements[0].Kind)
			require.Equal(t, KindAstroElement, f.Elements[1].Kind)
			require.Len(t, f.Lookup("element.p"), 2)
			require.Empty(t, f.Lookup("ghost"))
			require.Empty(t, f.Lookup("count"))
		})
	}
}

func TestAstroWithholdsCompilerAcceptedRawTitle(t *testing.T) {
	// Published Astro compiler 4.0.0 accepts this file and treats the
	// markup-looking bytes inside title as text. Forma reports a diagnostic.
	data, err := os.ReadFile("testdata/astro/RawTitle.astro")
	require.NoError(t, err)
	f, ok := Parse("RawTitle.astro", string(data))
	require.True(t, ok)
	require.False(t, f.Parsed)
	require.Empty(t, f.Elements)
	require.Contains(t, f.Errors, SyntaxError{Line: 1, Column: 8, Msg: "markup-in-raw-text"})
}

func TestAstroRawAndExpressionScope(t *testing.T) {
	const source = "<div is:raw><fake/></div>\n" +
		"{(() => { if (true) {} /<ghost\\/>/.test(''); return <p>text</p>; })()}\n" +
		"<Card content={<svg><path d=\"M1 1\"/></svg>}><b>authored</b></Card>"
	f, ok := Parse("Raw.astro", source)
	require.True(t, ok)
	require.True(t, f.Parsed, "%v", f.Errors)
	var keys []string
	for _, e := range f.Elements {
		keys = append(keys, e.Key)
	}
	require.Equal(t, []string{"element.div", "element.p", "element.Card", "element.b"}, keys)
}
