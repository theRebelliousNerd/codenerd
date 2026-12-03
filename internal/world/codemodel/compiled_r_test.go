package codemodel

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRDeclarationsFollowNativeSourceShapes(t *testing.T) {
	raw, err := os.ReadFile("testdata/r_declarations/valid.R")
	require.NoError(t, err)
	// Git may already have checked the fixture out with CRLF.
	source := strings.ReplaceAll(string(raw), "\r\n", "\n")
	file, ok := Parse("fixture.R", strings.ReplaceAll(source, "\n", "\r\n"))
	require.True(t, ok)
	require.True(t, file.Parsed)
	require.Empty(t, file.Errors)
	require.Empty(t, file.Package)
	require.Equal(t, source, file.Source)
	require.Len(t, file.Elements, 7)
	lf, ok := Parse("fixture.R", source)
	require.True(t, ok)
	require.Equal(t, lf.Elements, file.Elements)

	// The declaration names and line ranges follow R 4.5 parse/srcref for
	// ordinary bindings. Quoted targets and runtime binding forms are outside
	// the supported declaration projection.
	for i, want := range []struct {
		key, name, body string
		first, last     int
	}{
		{"extract", "extract", "extract <- function(x, threshold = 0L) {\n  local <- function(y) y\n  x[x > threshold]\n}", 2, 5},
		{"measure", "measure", "(function(xs) { length(xs) }) -> measure", 6, 6},
		{"normal", "normal", "normal = function(x) x + 1", 7, 7},
		{"wrapped", "wrapped", "wrapped <- (function(x) x * 2)", 8, 8},
		{"shorthand", "shorthand", "shorthand <- \\(x) x", 9, 9},
		{"dup#1", "dup", "dup <- function(x) x", 21, 21},
		{"dup#2", "dup", "dup <- function(x) x + 1", 22, 22},
	} {
		element := &file.Elements[i]
		require.Equal(t, want.key, element.Key)
		require.Equal(t, want.name, element.Name)
		require.Equal(t, KindFunction, element.Kind)
		require.Empty(t, element.Receiver)
		require.False(t, element.Exported)
		require.Equal(t, want.body, file.Text(element))
		require.Equal(t, want.first, element.StartLine)
		require.Equal(t, want.last, element.EndLine)
		require.Equal(t, want.first, element.DeclLine)
		require.Equal(t, want.name, file.Source[element.NameStart:element.NameEnd])
		require.Equal(t, Revision(want.body), element.Revision)
		require.Same(t, element, file.Element(want.key))
	}
	_, ok = Parse("fixture.Rmd", source)
	require.False(t, ok)
}

func TestRDeclaredFunctionsSurviveMalformedSibling(t *testing.T) {
	source, err := os.ReadFile("testdata/r_declarations/invalid.R")
	require.NoError(t, err)
	file, ok := Parse("partial.r", string(source))
	require.True(t, ok)
	require.False(t, file.Parsed)
	require.Error(t, file.Err)
	require.NotEmpty(t, file.Errors)
	require.Equal(t, 2, file.Errors[0].Line)
	require.Equal(t, 25, file.Errors[0].Column)
	// R identifies the unexpected '*'. The grammar identifies the preceding
	// '+', so keep its actual range rather than reusing R's position.
	for _, element := range file.Elements {
		if element.Kind == KindSyntaxError {
			require.Equal(t, "+", file.Text(&element))
		}
	}
	require.Nil(t, file.Element("broken"))
	first, last := file.Element("before"), file.Element("after")
	require.NotNil(t, first)
	require.NotNil(t, last)
	require.Equal(t, "before <- function(x) x", file.Text(first))
	require.Equal(t, "after <- function(x) { x }", file.Text(last))
	require.Equal(t, 3, last.StartLine)
}
