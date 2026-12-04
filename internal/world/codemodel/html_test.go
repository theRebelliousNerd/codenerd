package codemodel

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/net/html"
)

func TestHTMLSourceRanges(t *testing.T) {
	const source = "<!doctype html>\r\n<!-- <ghost> -->\r\n<MAIN ID=content>\r\n" +
		"<P id='x&#35;y'>café<p id='x#y'>again</p><img alt='a  b'><!-- outside img -->\r\n" +
		"<script>const x = '<phantom>';</script><STYLE>/* <phantom> */</STYLE>\r\n" +
		"<textarea><phantom></textarea><title><phantom></title><custom-display data-value=\"<phantom>\"/>\r\n" +
		"<br><br><header>Heading</header></MAIN>\r\n"
	f, ok := ParseRootForStructure("index.HTM", "", "", source)
	require.True(t, ok)
	require.True(t, f.Parsed)
	require.Equal(t, LangHTML, f.Language)
	want := []struct{ key, name, text string }{
		{"main#content", "MAIN", Normalize(source[len("<!doctype html>\r\n<!-- <ghost> -->\r\n") : len(source)-2])},
		{"p#x%23y@1", "P", "<P id='x&#35;y'>"},
		{"p#x%23y@2", "p", "<p id='x#y'>again</p>"},
		{"img", "img", "<img alt='a  b'>"},
		{"script", "script", "<script>const x = '<phantom>';</script>"},
		{"style", "STYLE", "<STYLE>/* <phantom> */</STYLE>"},
		{"textarea", "textarea", "<textarea><phantom></textarea>"},
		{"title", "title", "<title><phantom></title>"},
		{"custom-display", "custom-display", "<custom-display data-value=\"<phantom>\"/>"},
		{"br@1", "br", "<br>"},
		{"br@2", "br", "<br>"},
		{"header@1", "header", "<header>Heading</header>"},
	}
	require.Len(t, f.Elements, len(want))
	for i, expected := range want {
		e := &f.Elements[i]
		require.Equal(t, expected.key, e.Key)
		require.Equal(t, expected.name, e.Name)
		require.Equal(t, expected.name, f.Source[e.NameStart:e.NameEnd])
		require.Equal(t, expected.text, f.Text(e))
		require.Equal(t, Revision(expected.text), e.Revision)
	}
	require.Len(t, f.Lookup("BR"), 2)
	require.Len(t, f.Lookup("p#x%23y"), 2)
	require.Len(t, f.Lookup("p#x%23y@2"), 1)
	require.Empty(t, f.Lookup("p#X%23y"))
	require.Empty(t, f.Lookup("ghost"))
	require.Empty(t, f.Lookup("phantom"))
}

func TestHTMLIncompleteTokenKeepsCompleteTags(t *testing.T) {
	const source = "<main><P>ready</P></main>\n<img alt='unfinished"
	f, ok := Parse("index.html", source)
	require.True(t, ok)
	require.False(t, f.Parsed)
	require.Equal(t, []SyntaxError{{Line: 2, Column: 1, Msg: "incomplete HTML token"}}, f.Errors)
	require.Equal(t, "<P>ready</P>", f.Text(f.Element("p")))
	require.Empty(t, f.Lookup("img"))
	require.Equal(t, "<img alt='unfinished", f.Text(&f.Elements[len(f.Elements)-1]))
}

func TestHTMLRawTextOpeningSlashDoesNotInventTags(t *testing.T) {
	const source = "<script/>const s = '<img id=fake-script>'; </script>" +
		"<style/>/* <span id=fake-style> */</style>" +
		"<textarea/><input id=fake-textarea></textarea><p>real</p>"
	document, err := html.Parse(strings.NewReader(source))
	require.NoError(t, err)
	var authored []string
	for node := range document.Descendants() {
		if node.Type == html.ElementNode {
			switch node.Data {
			case "html", "head", "body":
			default:
				authored = append(authored, node.Data)
			}
		}
	}
	require.Equal(t, []string{"script", "style", "textarea", "p"}, authored)
	f, ok := Parse("page.html", source)
	require.True(t, ok)
	require.True(t, f.Parsed)
	var inventory []string
	for i := range f.Elements {
		e := &f.Elements[i]
		inventory = append(inventory, e.Name)
		require.True(t, strings.HasSuffix(f.Text(e), "</"+e.Name+">"), f.Text(e))
	}
	require.Equal(t, authored, inventory)
}
