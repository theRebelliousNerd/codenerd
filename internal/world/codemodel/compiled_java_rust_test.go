package codemodel

import (
	"reflect"
	"strings"
	"testing"
)

func TestJavaCompiledDeclarationsKeepOwnersAndOverloads(t *testing.T) {
	const source = `package pkg.tools;

// class Faux {}
public class Outer {
    public int count, next;
    private static final int MAX = 5;
    public Outer() {}
    int load() { return 1; }
    int load(int n) { return n; }
    class Nested { void run() {} }
}
`
	f, ok := ParseRoot("src/Outer.java", "/arbitrary/src/Outer.java", "/arbitrary", source)
	if !ok || !f.Parsed || f.Package != "pkg.tools" {
		t.Fatalf("Java model = %+v", f)
	}
	requireCompiledElement(t, f, "Outer", KindClass, "public class Outer")
	requireCompiledElement(t, f, "Outer.count", KindField, "public int count, next;")
	requireCompiledElement(t, f, "Outer.next", KindField, "public int count, next;")
	requireCompiledElement(t, f, "Outer.MAX", KindConst, "private static final int MAX")
	requireCompiledElement(t, f, "Outer.Outer", KindMethod, "public Outer() {}")
	requireCompiledElement(t, f, "Outer.load#1", KindMethod, "return 1;")
	requireCompiledElement(t, f, "Outer.load#2", KindMethod, "return n;")
	requireCompiledElement(t, f, "Outer.Nested.run", KindMethod, "void run()")
	if matches := f.Lookup("Outer.load"); len(matches) != 2 {
		t.Fatalf("qualified overloads = %+v", matches)
	}
	if matches := f.Lookup("Faux"); len(matches) != 0 {
		t.Fatalf("comment became a declaration: %+v", matches)
	}
	if len(f.Calls) != 0 || len(f.Imports) != 0 {
		t.Fatalf("declaration model claimed binding evidence: %+v", f)
	}
}

func TestRustCompiledDeclarationsKeepLexicalScopesAndSpans(t *testing.T) {
	const source = `mod service {
    pub struct Reader { value: usize }
    pub trait Read { fn read(&self) -> usize; }
    impl Reader {
        pub fn read(&self) -> usize { self.value }
    }
    impl Read for Reader {
        fn read(&self) -> usize { self.value }
    }
    enum Status { Ready, Pending }
    fn r#type() {}
}
fn standalone() {}
`
	f, ok := Parse("demo.rs", strings.ReplaceAll(source, "\n", "\r\n"))
	if !ok || !f.Parsed {
		t.Fatalf("Rust model parse = %v, errors %v", ok, f.Errors)
	}
	requireCompiledElement(t, f, "service", KindNamespace, "mod service")
	requireCompiledElement(t, f, "service.Reader.value", KindField, "value: usize")
	requireCompiledElement(t, f, "service.Read.read", KindMethod, "fn read(&self)")
	requireCompiledElement(t, f, "service.Reader.read", KindMethod, "pub fn read")
	requireCompiledElement(t, f, "service.Reader as Read.read", KindMethod, "fn read")
	requireCompiledElement(t, f, "service.Status.Ready", KindVariant, "Ready")
	requireCompiledElement(t, f, "service.r#type", KindFunction, "fn r#type")
	requireCompiledElement(t, f, "standalone", KindFunction, "fn standalone")
	if strings.Contains(f.Source, "\r") || len(f.Lookup("read")) != 3 {
		t.Fatalf("coordinate normalization or ambiguous lookup failed: %+v", f.Lookup("read"))
	}
	lf, _ := Parse("demo.rs", source)
	if !reflect.DeepEqual(lf.Elements, f.Elements) {
		t.Fatalf("line endings changed normalized spans or revisions: LF=%+v CRLF=%+v", lf.Elements, f.Elements)
	}
	if _, err := Apply(f, Change{Text: "replacement"}, nil, nil); err == nil {
		t.Fatal("read-only Rust declaration passed structural edit admission")
	}
	if _, err := RenameSites(f, "standalone", nil); err == nil {
		t.Fatal("read-only Rust declaration passed semantic rename admission")
	}
	if bad := ParseScript("demo.rs", source); bad.Parsed || bad.Err == nil {
		t.Fatal("Rust fell through the script parser")
	}
}

func TestCompiledSyntaxDeficitKeepsValidSibling(t *testing.T) {
	f, ok := Parse("source.rs", "fn good() {}\nfn broken( {\n")
	if !ok || f.Parsed || len(f.Errors) == 0 {
		t.Fatalf("missing syntax deficit: %+v", f)
	}
	requireCompiledElement(t, f, "good", KindFunction, "fn good() {}")
	hasError := false
	for _, e := range f.Elements {
		hasError = hasError || e.Kind == KindSyntaxError
	}
	if !hasError {
		t.Fatalf("no parse deficit element: %+v", f.Elements)
	}
}

func requireCompiledElement(t *testing.T, f *File, key string, kind Kind, source string) {
	t.Helper()
	e := f.Element(key)
	if e == nil || e.Kind != kind || !strings.Contains(f.Text(e), source) ||
		e.NameStart < e.Start || e.NameEnd > e.End || f.Source[e.NameStart:e.NameEnd] != e.Name ||
		e.Revision != Revision(f.Text(e)) || e.StartLine < 1 || e.EndLine < e.StartLine {
		t.Fatalf("invalid %q in %v: %+v", key, f.Elements, e)
	}
}

func TestCompiledHeaderLanguageHonorsExtensionIdentity(t *testing.T) {
	const cpp = "class Reader { public: int value; };"
	for _, path := range []string{"reader.C", "reader.H", "reader.hh", "reader.hpp"} {
		f, ok := Parse(path, cpp)
		if !ok || f.Language != LangCPP || !f.Parsed || f.Element("Reader") == nil {
			t.Errorf("%s model: %+v", path, f)
		}
	}
	f, ok := Parse("reader.h", cpp)
	if !ok || f.Language != LangC || f.Parsed || len(f.Errors) == 0 {
		t.Fatalf("lowercase .h unexpectedly changed language instead of reporting a C syntax deficit: %+v", f)
	}
}
