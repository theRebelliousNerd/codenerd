package codemodel

import (
	"strings"
	"testing"
)

func TestKotlinGrammarWrittenKindsAndPackage(t *testing.T) {
	const source = `package sample.app

const val LENGTH = 1
typealias Count = Int
interface Reader {
    fun read(): String
}
data class Record(val title: String, other: Boolean) {
    companion object Factory {
        fun make(): Record = TODO()
    }
    constructor(title: String) : this(title, false)
}
object Registry {
    fun current() = 17
}
class Container {
    companion object {
        fun ready() = true
    }
}
enum class Mode {
    On, Off;
    fun code() = 1
}
fun String.title(): String = this
fun Int.title(): String = toString()
fun List<String>.tag(): String = first()
val String.longName: String
    get() = this
`
	model, ok := Parse("Fixture.kt", source)
	if !ok || !model.Parsed || model.Package != "sample.app" {
		t.Fatalf("Kotlin source did not parse with a package: %+v", model)
	}
	want := map[string]Kind{
		"LENGTH": KindConst, "Count": KindType, "Reader": KindInterface, "Reader.read": KindMethod,
		"Record": KindClass, "Record.title": KindField, "Record.Factory": KindObject,
		"Record.Factory.make": KindMethod, "Record.constructor": KindMethod,
		"Registry": KindObject, "Registry.current": KindMethod, "Mode": KindEnum,
		"Mode.On": KindVariant, "Mode.Off": KindVariant, "Mode.code": KindMethod,
		"extension String.title": KindFunction, "extension Int.title": KindFunction,
		"Container.Companion.ready": KindMethod, "extension List<String>.tag": KindFunction,
		"extension String.longName": KindVar,
	}
	for _, e := range model.Elements {
		if expected, found := want[e.Key]; found {
			if e.Kind != expected {
				t.Errorf("%s kind %s, want %s", e.Key, e.Kind, expected)
			}
			delete(want, e.Key)
		}
		if e.Key == "Record.other" || e.Key == "Container.Companion" {
			t.Fatalf("inferred name became a positional declaration: %s", e.Key)
		}
	}
	if len(want) != 0 {
		t.Fatalf("missing Kotlin declarations: %v", want)
	}
}

func TestKotlinCompactInterfacePreservesDeclarations(t *testing.T) {
	const source = `package reader
// interface Mirage { fun read(): String }
interface Reader { fun read(): String }
interface GenericReader<T> { suspend fun read(): T /* café */ }
interface ExplicitReader { fun read(): String; }
interface NoSpaceReader { fun read(): String}
interface MultiReader { fun read(): String  fun count(): Int fun ready(): Boolean }
val label: String = "interface Mirage { fun read(): String }"
`
	model, ok := Parse("Fixture.kt", strings.ReplaceAll(source, "\n", "\r\n"))
	if !ok || !model.Parsed || model.Source != source || len(model.Errors) != 0 {
		t.Fatalf("compact interface produced a diagnostic or changed source: %+v", model)
	}
	for _, tc := range []struct {
		key, text string
		line      int
	}{
		{"Reader.read", "fun read(): String", 3},
		{"GenericReader.read", "suspend fun read(): T", 4},
		{"ExplicitReader.read", "fun read(): String", 5},
		{"NoSpaceReader.read", "fun read(): String", 6},
		{"MultiReader.read", "fun read(): String", 7},
		{"MultiReader.count", "fun count(): Int", 7},
		{"MultiReader.ready", "fun ready(): Boolean", 7},
	} {
		e := model.Element(tc.key)
		if e == nil || e.Kind != KindMethod || e.StartLine != tc.line || e.EndLine != tc.line ||
			model.Text(e) != tc.text || model.Source[e.NameStart:e.NameEnd] != e.Name ||
			e.Receiver != strings.Split(tc.key, ".")[0] || e.Revision != Revision(tc.text) {
			t.Errorf("loss of original declaration for %s: %+v", tc.key, e)
		}
	}
	e := model.Element("GenericReader")
	if e == nil || model.Text(e) != "interface GenericReader<T> { suspend fun read(): T /* café */ }" {
		t.Fatalf("interface or UTF-8 comment was changed: %+v", e)
	}
	if model.Element("Mirage") != nil {
		t.Fatal("same-name text in a comment or string was indexed as a declaration")
	}
}

func TestKotlinCompactInterfaceDoesNotHideOtherErrors(t *testing.T) {
	for name, source := range map[string]string{
		"missing return type":   "interface Reader { fun read(): }",
		"missing closing brace": "interface Reader { fun read(): String",
		"unrelated error":       "interface Reader { fun read(): String }\nfun bad() =",
	} {
		t.Run(name, func(t *testing.T) {
			model, ok := Parse("Broken.kt", source)
			if !ok || model.Parsed || len(model.Errors) == 0 || model.Source != source {
				t.Fatalf("source did not preserve a positioned diagnostic: %+v", model)
			}
		})
	}
}

func TestKotlinCompactRecoveryKeepsUnsupportedGrammarBoundaries(t *testing.T) {
	for _, source := range []string{
		"class Reader { fun read(): String fun write(): Int }",
		"interface Reader { fun read(): String fun write(): }",
		"interface Reader { fun read(): String fun write(): Int }\nfun bad() =",
		`interface Reader { fun read(): String = "label: String fun ghost" fun write(): Int }`,
		`interface Reader { fun read(): String /* label: String fun ghost */ fun write(): Int }`,
		"interface Reader { fun read(): String ??? }",
		"class Reader { fun read(): String }",
	} {
		model, ok := Parse("OutsideRecovery.kt", source)
		if !ok || model.Parsed || len(model.Errors) == 0 || model.Source != source {
			t.Errorf("expected a pinned-grammar diagnostic for %q: %+v", source, model)
		}
	}
}
