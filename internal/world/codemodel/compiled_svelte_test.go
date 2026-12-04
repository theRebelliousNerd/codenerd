package codemodel

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSvelteAuthoredRegions(t *testing.T) {
	data, err := os.ReadFile("testdata/svelte/Fixture.svelte")
	require.NoError(t, err)
	source := Normalize(string(data))
	type region struct {
		key  string
		kind Kind
		text string
	}
	expected := []region{
		{"script#1", KindSvelteScript, "<script context=\"module\">\n  export const version = 1;\n</script>"},
		{"script#2", KindSvelteScript, "<script>\n  let count = 1;\n  let items = [1, 2];\n  const text = '<ghost>';\n</script>"},
		{"style", KindSvelteStyle, "<style>\n  .panel { display: grid }\n</style>"},
		{"element.section", KindSvelteElement, strings.TrimSuffix(source[strings.Index(source, "<section"):], "\n")},
		{"element.header", KindSvelteElement, "<header>café  au lait</header>"},
		{"element.p#1", KindSvelteElement, "<p title=\"a  b\">First</p>"},
		{"element.p#2", KindSvelteElement, "<p>Again</p>"},
		{"element.p#3", KindSvelteElement, "<p>Alternate</p>"},
		{"element.span", KindSvelteElement, "<span>{item}</span>"},
		{"element.input", KindSvelteElement, "<input type=\"text\">"},
		{"element.br", KindSvelteElement, "<br>"},
	}
	for _, ending := range []struct{ name, newline string }{
		{"LF", "\n"},
		{"CRLF", "\r\n"},
	} {
		t.Run(ending.name, func(t *testing.T) {
			f, ok := Parse("Fixture.SVELTE", strings.ReplaceAll(source, "\n", ending.newline))
			require.True(t, ok)
			require.True(t, f.Parsed, "%+v", f.Errors)
			require.Len(t, f.Elements, len(expected))
			for i, want := range expected {
				e := &f.Elements[i]
				require.Equal(t, want.key, e.Key)
				require.Equal(t, want.kind, e.Kind)
				require.Equal(t, want.text, f.Text(e))
				require.Equal(t, e.Name, f.Source[e.NameStart:e.NameEnd])
				require.Empty(t, e.Receiver)
				require.Equal(t, Revision(want.text), e.Revision)
			}
			require.Equal(t, "<script context=\"module\">", f.Element("script#1").Signature)
			require.Len(t, f.Lookup("p"), 3)
			require.Len(t, f.Lookup("element.p"), 3)
			require.Empty(t, f.Lookup("ghost"))
			require.Empty(t, f.Lookup("count"))
		})
	}
}

func TestSvelteUnrecognizedTemplateKeepsCompleteRegions(t *testing.T) {
	const source = "<script>let one = 1;</script>\n{#snippet badge()}<p>{one}</p>{/snippet}\n<aside>ready</aside>"
	f, ok := Parse("Fixture.svelte", source)
	require.True(t, ok)
	require.False(t, f.Parsed)
	require.NotEmpty(t, f.Errors)
	require.Equal(t, 2, f.Errors[0].Line)
	require.NotNil(t, f.Element("script"))
	require.NotNil(t, f.Element("element.aside"))
	require.Empty(t, f.Lookup("badge"))
}
