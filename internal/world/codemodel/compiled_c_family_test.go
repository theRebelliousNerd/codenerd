package codemodel

import (
	"strings"
	"testing"
)

func TestCHeaderDeclarationsAndDeclaratorKinds(t *testing.T) {
	const source = `#ifndef HEADER
#define HEADER
int prototype(int value);
int (*factory(int flag))(double);
int (*handler)(int);
typedef struct Word { const int size; int (*callback)(int); } Word, *WordPtr;
typedef struct { int count; } Counter;
struct Token { int value; };
struct Token *current;
enum Shade { Light, Dark };
#endif
`
	file, ok := Parse("include/probe.h", source)
	if !ok || !file.Parsed || file.Language != LangC {
		t.Fatalf("C header did not parse: %+v", file)
	}
	for _, want := range []struct {
		key  string
		kind Kind
		text string
	}{
		{"prototype", KindFunction, "int prototype(int value);"},
		{"factory", KindFunction, "int (*factory(int flag))(double);"},
		{"handler", KindVar, "int (*handler)(int);"},
		{"Word.size", KindVar, "const int size;"},
		{"Word.callback", KindVar, "int (*callback)(int);"},
		{"WordPtr", KindType, "*WordPtr;"},
		{"Counter.count", KindVar, "int count;"},
		{"Token.value", KindVar, "int value;"},
		{"current", KindVar, "struct Token *current;"},
		{"Shade.Light", KindConst, "Light"},
	} {
		assertCompiledCDecl(t, file, want.key, want.kind, want.text)
	}
	if got := file.Lookup("Token"); len(got) != 1 || got[0].Kind != KindStruct {
		t.Fatalf("a tag reference must not invent another declaration: %+v", got)
	}
	if got := file.Lookup("Word"); len(got) != 2 || got[0].Key == got[1].Key {
		t.Fatalf("tag and typedef must remain distinct source declarations: %+v", got)
	}
}

func TestCPPHeaderAndQualifiedOverloadsKeepLexicalOwners(t *testing.T) {
	const source = `namespace Outer::Inner {
class Widget {
 public:
  Widget();
  ~Widget();
  int run(int n) const;
  int run(double n);
  using ID = int;
  struct Nested { void reset(); };
};
}
int Outer::Inner::Widget::run(int n) const { return n; }
void Outer::Inner::Widget::Nested::reset() {}
template <typename T> T identity(T value) { return value; }
extern "C" int adapter(int value);
`
	for _, path := range []string{"include/probe.hpp", "src/probe.cpp"} {
		t.Run(path, func(t *testing.T) {
			file, ok := Parse(path, source)
			if !ok || !file.Parsed || file.Language != LangCPP {
				t.Fatalf("C++ declarations did not parse: %+v", file)
			}
			assertCompiledCDecl(t, file, "Outer.Inner.Widget", KindClass, "class Widget")
			assertCompiledCDecl(t, file, "Outer.Inner.Widget.Widget", KindMethod, "Widget();")
			assertCompiledCDecl(t, file, "Outer.Inner.Widget.~Widget", KindMethod, "~Widget();")
			assertCompiledCDecl(t, file, "Outer.Inner.Widget.ID", KindType, "using ID = int;")
			assertCompiledCDecl(t, file, "identity", KindFunction, "template <typename T> T identity")
			assertCompiledCDecl(t, file, "adapter", KindFunction, `extern "C" int adapter(int value);`)
			runs := file.Lookup("Outer.Inner.Widget.run")
			if len(runs) != 3 {
				t.Fatalf("overloaded run lookup = %+v, want three source declarations", runs)
			}
			for i, wanted := range []string{"run(int n) const;", "run(double n);", "return n;"} {
				if !strings.Contains(file.Text(runs[i]), wanted) || file.Element(runs[i].Key) == nil {
					t.Errorf("overload %d lost its exact address and source: %+v", i, runs[i])
				}
			}
			if got := file.Lookup("Outer.Inner.Widget.Nested.reset"); len(got) != 2 || got[0].Key == got[1].Key {
				t.Errorf("nested method declaration and definition = %+v", got)
			}
		})
	}
}

func TestCPPDefinitionsRetainRelativeNamespaceOwner(t *testing.T) {
	const source = `namespace A::B {
struct C { int run(); };
int C::run() { return 1; }
struct D { int run(); };
int B::D::run() { return 2; }
struct E { int run(); };
int A::B::E::run() { return 3; }
struct B { int run(); };
int B::run() { return 4; }
}`
	file, ok := Parse("relative.cpp", source)
	if !ok || !file.Parsed {
		t.Fatalf("valid C++ namespace file did not parse: %+v", file)
	}
	for _, key := range []string{"A.B.C.run", "A.B.D.run", "A.B.E.run", "A.B.B.run"} {
		got := file.Lookup(key)
		if len(got) != 2 || got[0].Key == got[1].Key {
			t.Errorf("%s: expected two distinct source locations, got %+v from %v", key, got, compiledCKeys(file))
		}
	}
}

func TestCSharpNamespacesNestedTypesAndOverloads(t *testing.T) {
	const source = `namespace Outer.Inner;
public record Widget(int Number) {
  public Widget(int n, string s) : this(n) { }
  public int Run(int n) => n;
  public int Run(string text) { return text.Length; }
  public int Value { get; set; }
  public int this[int idx] => idx;
  public const int Limit = 1;
  private int x, y;
  public event EventHandler Changed;
  public delegate void Observe(int n);
  public struct Nested { public void Reset() { } }
}
public enum Shade { Light, Dark = 2 }
`
	file, ok := Parse("src/Widget.cs", source)
	if !ok || !file.Parsed || file.Language != LangCSharp {
		t.Fatalf("C# declarations did not parse: %+v", file)
	}
	for _, want := range []struct {
		key  string
		kind Kind
		text string
	}{
		{"Outer.Inner", KindNamespace, "namespace Outer.Inner;"},
		{"Outer.Inner.Widget", KindClass, "public record Widget"},
		{"Outer.Inner.Widget.Widget", KindMethod, ": this(n)"},
		{"Outer.Inner.Widget.Value", KindVar, "{ get; set; }"},
		{"Outer.Inner.Widget.this", KindVar, "this[int idx]"},
		{"Outer.Inner.Widget.Limit", KindConst, "const int Limit = 1;"},
		{"Outer.Inner.Widget.x", KindVar, "private int x, y;"},
		{"Outer.Inner.Widget.y", KindVar, "private int x, y;"},
		{"Outer.Inner.Widget.Changed", KindVar, "event EventHandler Changed;"},
		{"Outer.Inner.Widget.Observe", KindType, "delegate void Observe"},
		{"Outer.Inner.Widget.Nested.Reset", KindMethod, "void Reset()"},
		{"Outer.Inner.Shade.Dark", KindConst, "Dark = 2"},
	} {
		assertCompiledCDecl(t, file, want.key, want.kind, want.text)
	}
	if got := file.Lookup("Run"); len(got) != 2 || got[0].Key == got[1].Key {
		t.Fatalf("C# overload lookup = %+v", got)
	}
	legacy, _ := Parse("Legacy.cs", `namespace Legacy { interface IWorker { int Work(); } }`)
	assertCompiledCDecl(t, legacy, "Legacy.IWorker.Work", KindMethod, "int Work();")
}

func TestCompiledCDeclarationsKeepNearbyGoodSpansInBrokenFiles(t *testing.T) {
	for _, tc := range []struct {
		path, src, before, after string
		kind                     Kind
	}{
		{"x.c", "int before(void);\nint broken = ;\nint after(void);\n", "before", "after", KindFunction},
		{"x.cpp", "namespace N {\nint before();\nint broken = ;\nint after();\n}\n", "N.before", "N.after", KindFunction},
		{"x.cs", "namespace N;\nclass C { void Before() {} int broken = ; void After() {} }\n", "N.C.Before", "N.C.After", KindMethod},
	} {
		t.Run(tc.path, func(t *testing.T) {
			file, ok := Parse(tc.path, tc.src)
			if !ok || file.Parsed || len(file.Errors) == 0 {
				t.Fatalf("expected real syntax diagnostics: %+v", file)
			}
			assertCompiledCDecl(t, file, tc.before, tc.kind, "(")
			assertCompiledCDecl(t, file, tc.after, tc.kind, "(")
		})
	}
}

func assertCompiledCDecl(t *testing.T, file *File, key string, kind Kind, text string) {
	t.Helper()
	e := file.Element(key)
	if e == nil {
		t.Errorf("missing %s in %v", key, compiledCKeys(file))
		return
	}
	if e.Kind != kind || !strings.Contains(file.Text(e), text) {
		t.Errorf("%s: got kind %s and bytes %q, want kind %s and %q", key, e.Kind, file.Text(e), kind, text)
	}
	if got := file.Source[e.NameStart:e.NameEnd]; got != e.Name {
		t.Errorf("%s: name span = %q, want %q", key, got, e.Name)
	}
}

func compiledCKeys(file *File) []string {
	keys := make([]string, len(file.Elements))
	for i, e := range file.Elements {
		keys[i] = e.Key
	}
	return keys
}

func TestNativeConversionNamesAndVisibility(t *testing.T) {
	for _, tc := range []struct {
		path, source, key, name string
		count                   int
		exported                bool
	}{
		{"convert.cpp", "namespace N { struct C { explicit operator bool() const; }; C::operator bool() const { return true; } }", "N.C.operator bool", "operator bool", 2, false},
		{"Convert.cs", "namespace N; public class C { public static explicit operator int(C value) => 0; }", "N.C.operator int", "operator int", 1, true},
	} {
		t.Run(tc.path, func(t *testing.T) {
			file, ok := Parse(tc.path, tc.source)
			if !ok || !file.Parsed {
				t.Fatalf("expected clean parse: %+v", file)
			}
			elements := file.Lookup(tc.key)
			if len(elements) != tc.count {
				t.Fatalf("lookup %q = %+v, want %d from %v", tc.key, elements, tc.count, compiledCKeys(file))
			}
			for _, e := range elements {
				if e.Name != tc.name || e.Exported != tc.exported || file.Source[e.NameStart:e.NameEnd] != tc.name {
					t.Errorf("unexpected declaration: %+v", e)
				}
			}
		})
	}
	file, _ := Parse("Convert.cs", "public class C { public const int First = 1, Second = 2; private int hidden; }")
	for _, key := range []string{"C", "C.First", "C.Second"} {
		if e := file.Element(key); e == nil || !e.Exported {
			t.Errorf("explicitly public declaration %s lost visibility: %+v", key, e)
		}
	}
	if e := file.Element("C.hidden"); e == nil || e.Exported {
		t.Errorf("private declaration was absent or advertised as public: %+v", e)
	}
}

func TestCPPQualifiedDefinitionsRequireMemberEvidence(t *testing.T) {
	const source = `namespace api::inner {
class Outer {
public:
    struct Box {
        int read(int value);
        double read(double value) const;
        explicit operator bool() const;
    };
};
namespace utility { auto read() -> const int; }
int Outer::Box::read(int value) { return value; }
double Outer::Box::read(double value) const { return value; }
Outer::Box::operator bool() const { return true; }
auto utility::read() -> const int { return 1; }
}
int HeaderOwner::ordinary() { return 1; }
int HeaderOwner::qualified() const { return 1; }
HeaderOwner::operator bool() const { return true; }
#if FROM_HEADER
struct Conditional { int run(); };
#endif
int Conditional::run() { return 1; }
namespace { struct Collision { int run(); }; }
namespace Collision { int run(); }
int ::Collision::run() { return 1; }
`
	model, ok := Parse("member.cpp", source)
	if !ok || !model.Parsed {
		t.Fatalf("fixtures must parse: %+v", model)
	}
	for _, tc := range []struct {
		key, owner, name, text string
		kind                   Kind
	}{
		{"api.inner.Outer.Box.read#1", "api.inner.Outer.Box", "read", "int read(int value);", KindMethod},
		{"api.inner.Outer.Box.read#2", "api.inner.Outer.Box", "read", "double read(double value) const;", KindMethod},
		{"api.inner.Outer.Box.read#3", "api.inner.Outer.Box", "read", "int Outer::Box::read(int value) { return value; }", KindMethod},
		{"api.inner.Outer.Box.read#4", "api.inner.Outer.Box", "read", "double Outer::Box::read(double value) const { return value; }", KindMethod},
		{"api.inner.Outer.Box.operator bool#2", "api.inner.Outer.Box", "operator bool", "Outer::Box::operator bool() const { return true; }", KindMethod},
		{"api.inner.utility.read#2", "api.inner.utility", "read", "auto utility::read() -> const int { return 1; }", KindFunction},
		{"HeaderOwner.ordinary", "HeaderOwner", "ordinary", "int HeaderOwner::ordinary() { return 1; }", KindFunction},
		{"HeaderOwner.qualified", "HeaderOwner", "qualified", "int HeaderOwner::qualified() const { return 1; }", KindMethod},
		{"HeaderOwner.operator bool", "HeaderOwner", "operator bool", "HeaderOwner::operator bool() const { return true; }", KindMethod},
		{"Conditional.run#2", "Conditional", "run", "int Conditional::run() { return 1; }", KindFunction},
		{"Collision.run#3", "Collision", "run", "int ::Collision::run() { return 1; }", KindFunction},
	} {
		e := model.Element(tc.key)
		if e == nil || e.Kind != tc.kind || e.Receiver != tc.owner || model.Text(e) != tc.text ||
			model.Source[e.NameStart:e.NameEnd] != tc.name || e.Revision != Revision(tc.text) || e.Exported {
			t.Errorf("projection of %s = %+v, want %s with original owner and spans", tc.key, e, tc.kind)
		}
	}
}
