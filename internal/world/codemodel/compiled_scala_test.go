package codemodel

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestScalaDeclarationsKeepWrittenScopesAndRanges(t *testing.T) {
	source := "package demo\npackage brace\n" +
		"trait Reader { def read(): String }\n" +
		"class Service extends Reader {\n" +
		"  object Inner { def nested: Int = 1 }\n" +
		"  def read(): String = { def localOnly = \"ok\"; localOnly }\n" +
		"  val instance = new Reader { def read(): String = \"anonymous\" }\n" +
		"  val example = \"class StringOnly\" // def commentOnly = 1\n" +
		"}\n" +
		"object Service { def read(): String = \"service\" }\n" +
		"package nested { class InBlock }\n" +
		"class AfterPackage\n"
	file, ok := Parse("fixture.scala", strings.ReplaceAll(source, "\n", "\r\n"))
	require.True(t, ok)
	require.NoError(t, file.Err)
	var keys []string
	for _, element := range file.Elements {
		keys = append(keys, element.Key)
	}
	require.Equal(t, []string{
		"demo.brace.Reader", "demo.brace.Reader.read",
		"demo.brace.Service", "demo.brace.Service.Inner#object", "demo.brace.Service.Inner#object.nested",
		"demo.brace.Service.read", "demo.brace.Service#object", "demo.brace.Service#object.read",
		"demo.brace.nested.InBlock", "demo.brace.AfterPackage",
	}, keys)
	require.Equal(t, KindTrait, file.Elements[0].Kind)
	require.Equal(t, KindMethod, file.Elements[1].Kind)
	require.Equal(t, KindClass, file.Elements[2].Kind)
	require.Equal(t, KindObject, file.Elements[3].Kind)
	method := file.Elements[7]
	require.Equal(t, "demo.brace.Service#object", method.Receiver)
	require.Equal(t, 10, method.StartLine)
	require.Equal(t, 10, method.EndLine)
	require.Equal(t, "def read(): String = \"service\"", file.Source[method.Start:method.End])
	require.Equal(t, "read", file.Source[method.NameStart:method.NameEnd])
	require.Equal(t, Revision(file.Source[method.Start:method.End]), method.Revision)
	require.False(t, method.Exported)
}

func TestScalaIndentedTopLevelAndDiagnosticNeighbors(t *testing.T) {
	source := "package demo.indent\n" +
		"trait Reader:\n  def read(): Int\n" +
		"object Service:\n  def read(): Int =\n    def localOnly(): Int = 42\n    localOnly()\n  class Nested\nend Service\n" +
		"def answer(): Int =\n  Service.read()\n" +
		"enum Color { case Red }\nextension (text: String) { def unseenExtension = text }\n"
	file, ok := Parse("indent.scala", source)
	require.True(t, ok)
	require.NoError(t, file.Err)
	var keys []string
	for _, element := range file.Elements {
		keys = append(keys, element.Key)
	}
	require.Equal(t, []string{"demo.indent.Reader", "demo.indent.Reader.read", "demo.indent.Service#object",
		"demo.indent.Service#object.read", "demo.indent.Service#object.Nested", "demo.indent.answer"}, keys)
	answer := file.Elements[5]
	require.Equal(t, KindFunction, answer.Kind)
	require.Equal(t, 10, answer.StartLine)
	require.Equal(t, 11, answer.EndLine)
	require.Equal(t, "def answer(): Int =\n  Service.read()", strings.TrimSuffix(file.Source[answer.Start:answer.End], "\n"))

	bad := "trait Before:\n  def fine(): Int\nobject Broken {\n  def ruined(: = 4\n}\nobject After {\n  def stillWorks(): Int = 1\n}\n"
	file, ok = Parse("malformed.scala", bad)
	require.True(t, ok)
	require.Error(t, file.Err)
	require.False(t, file.Parsed)
	require.NotEmpty(t, file.Errors)
	require.Equal(t, 4, file.Errors[0].Line)
	require.Positive(t, file.Errors[0].Column)
	keys = keys[:0]
	for _, element := range file.Elements {
		if element.Kind != KindSyntaxError {
			keys = append(keys, element.Key)
		}
	}
	require.Equal(t, []string{"Before", "Before.fine", "After#object", "After#object.stillWorks"}, keys)
}
