package codemodel

import "testing"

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

func TestKotlinCompactBodyGrammarLimitRetainsOtherDeclarations(t *testing.T) {
	const source = `interface Small { fun get(): Int }

class After {
    fun fresh() = 7
}
`
	model, ok := Parse("Fixture.kt", source)
	if !ok || model.Parsed || len(model.Errors) == 0 || model.Errors[0].Line != 1 {
		t.Fatalf("expected the pinned grammar's positioned compact-body error: %+v", model)
	}
	for _, declaration := range model.Elements {
		if declaration.Key == "After.fresh" {
			return
		}
	}
	t.Fatal("valid later declaration disappeared after a compact-body parse error")
}
