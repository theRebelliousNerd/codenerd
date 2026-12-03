package codemodel

import (
	"strings"
	"testing"
)

func TestSwiftGrammarWrittenKindsAndExtensionScopes(t *testing.T) {
	const source = `import Foundation
public protocol Runner {
    var title: String { get }
    func run(_ value: Int) -> String
}
public struct Worker: Runner {
    public var title: String
    let one = 1, two = 2
    struct Nested { let value: Int }
    public init(title: String) { self.title = title }
    public func run(_ value: Int) -> String { String(value) }
    subscript(index: Int) -> String { title }
}
extension Worker { func extra() {} }
extension Worker { func extra() {} }
extension Outer.Nested { func inspect() {} }
enum Result { case one, two; case some(String) }
actor Driver { func drive() async throws -> String { "" } }
typealias Alias = Worker
let prefix = "café"
func top() { func local() {} }
`
	model, ok := Parse("Fixture.swift", source)
	if !ok || !model.Parsed {
		t.Fatalf("realistic Swift declarations did not parse: %+v", model)
	}
	want := map[string]Kind{
		"Runner": KindProtocol, "Runner.title": KindField, "Runner.run": KindMethod,
		"Worker": KindStruct, "Worker.title": KindField, "Worker.one": KindField, "Worker.two": KindField,
		"Worker.Nested": KindStruct, "Worker.Nested.value": KindField,
		"Worker.init": KindMethod, "Worker.run": KindMethod, "Worker.subscript": KindMethod,
		"Result": KindEnum, "Result.one": KindVariant, "Result.two": KindVariant, "Result.some": KindVariant,
		"Driver": KindActor, "Driver.drive": KindMethod, "Alias": KindType, "prefix": KindConst, "top": KindFunction,
	}
	owners := map[string]bool{}
	for _, e := range model.Elements {
		if strings.HasPrefix(e.Receiver, "extension Worker@") {
			owners[e.Receiver] = true
		}
		if e.Name == "local" || e.Name == "Foundation" {
			t.Errorf("non-declaration scope was emitted: %+v", e)
		}
		if k, exists := want[e.Key]; exists {
			if e.Kind != k {
				t.Errorf("%s: kind %s, need %s", e.Key, e.Kind, k)
			}
			delete(want, e.Key)
		}
	}
	if len(want) != 0 || len(owners) != 2 {
		t.Fatalf("missing declarations = %v, extension owners = %v", want, owners)
	}
}

func TestSwiftGrammarPreservesSimpleTypedThrowsSource(t *testing.T) {
	const source = `@attached(member)
public macro Traced() = #externalMacro(module: "Macros", type: "TracedMacro")
enum ParseError: Error { case invalid }
protocol Reader { func read() throws(ParseError) -> String }
struct Worker {
    init() throws(ParseError) {}
    func inspect() throws(ParseError) -> String { "café" }
}
func supported() throws {}
`
	model, ok := Parse("Modern.swift", strings.ReplaceAll(source, "\n", "\r\n"))
	if !ok || !model.Parsed || len(model.Errors) != 0 || model.Source != source {
		t.Fatalf("expected clean source-preserving declaration evidence: %+v", model)
	}
	for _, key := range []string{"Reader.read", "Worker.init", "Worker.inspect"} {
		e := model.Element(key)
		if e == nil || e.Kind != KindMethod || !strings.Contains(model.Text(e), "throws(ParseError)") ||
			model.Source[e.NameStart:e.NameEnd] != e.Name || e.Revision != Revision(model.Text(e)) {
			t.Errorf("typed throws lost span, signature or revision for %s: %+v", key, e)
		}
	}
	for name, kind := range map[string]Kind{"Traced": KindMacro, "supported": KindFunction} {
		if e := model.Element(name); e == nil || e.Kind != kind {
			t.Errorf("unaffected declaration %s = %+v", name, e)
		}
	}
	if e := model.Element("Worker.inspect"); e == nil || model.Text(e) != `func inspect() throws(ParseError) -> String { "café" }` {
		t.Fatalf("literal declaration bytes were not preserved: %+v", e)
	}
}

func TestSwiftGrammarPreservesAsyncQualifiedGenericTypedThrows(t *testing.T) {
	const source = `enum Outer {
    enum Failure<T: Error>: Error { case wrapped(T) }
}
enum ReadFailure: Error { case unavailable }
// async throws(Outer.Failure<ReadFailure>)
protocol Reader {
    func read() async throws(Outer.Failure<ReadFailure>) -> String
}
struct Worker {
    init() async throws(Outer.Failure<ReadFailure>) {}
    func read() async throws(Outer.Failure<
        Outer.Failure<ReadFailure>
    >) -> String { "café throws(Outer.Failure<ReadFailure>)" }
}
func scoped() throws(Outer.Failure<ReadFailure,>) {}
func basic() async throws(ReadFailure) {}
enum Plain { enum Failure: Error { case unavailable } }
func qualified() throws(Plain.Failure) {}
protocol Sink {
    func flush() async throws(Outer.Failure<ReadFailure>)
}
`
	model, ok := Parse("Async.swift", strings.ReplaceAll(source, "\n", "\r\n"))
	if !ok || !model.Parsed || len(model.Errors) != 0 || model.Source != source {
		t.Fatalf("expected clean normalized original source: %+v", model)
	}
	for _, key := range []string{"Reader.read", "Worker.init", "Worker.read", "scoped"} {
		e := model.Element(key)
		if e == nil || !strings.Contains(model.Text(e), "throws(Outer.Failure<") ||
			model.Source[e.NameStart:e.NameEnd] != e.Name || e.Revision != Revision(model.Text(e)) {
			t.Errorf("typed throws lost declaration, name span or revision for %s: %+v", key, e)
		}
	}
	if basic := model.Element("basic"); basic == nil || model.Text(basic) != "func basic() async throws(ReadFailure) {}" {
		t.Fatalf("async simple throws was not preserved: %+v", basic)
	}
	if qualified := model.Element("qualified"); qualified == nil || model.Text(qualified) != "func qualified() throws(Plain.Failure) {}" {
		t.Fatalf("qualified nominal throws was not preserved: %+v", qualified)
	}
	const flush = "func flush() async throws(Outer.Failure<ReadFailure>)"
	if e := model.Element("Sink.flush"); e == nil || model.Text(e) != flush || e.Signature != flush || e.Revision != Revision(flush) {
		t.Fatalf("bodyless requirement ended before its type: %+v", e)
	}
	e := model.Element("Worker.read")
	if e == nil || e.StartLine != 11 || e.EndLine != 13 ||
		!strings.Contains(model.Text(e), `"café throws(Outer.Failure<ReadFailure>)"`) {
		t.Fatalf("string literal or multiline span changed: %+v", e)
	}
}

func TestSwiftGrammarKeepsRealAndUnsupportedErrorsVisible(t *testing.T) {
	for name, body := range map[string]string{
		"missing token":               "func bad() throws(ParseError {}",
		"keyword instead of type":     "func bad() throws(true) {}",
		"placeholder instead of type": "func bad() throws(_) {}",
		"rethrows":                    "func bad() rethrows(ParseError) {}",
		"duplicate throws":            "func bad() throws(ParseError) throws {}",
		"misplaced async":             "func bad() throws(ParseError) async {}",
		"invalid body":                "func bad() throws(ParseError) { throw }",
		"qualified empty name":        "func bad() throws(Module.) {}",
		"generic missing argument":    "func bad() async throws(Module.Failure<>) {}",
		"generic empty internal arg":  "func bad() async throws(Module.Failure<ParseError,,OtherError>) {}",
		"generic excess suffix":       "func bad() async throws(Module.Failure<ParseError>>) {}",
		"async duplicate":             "func bad() async async throws(ParseError) {}",
		"reversed modifiers":          "func bad() throws(Module.ParseError) async {}",
		"keyword member":              "func bad() throws(Module.true) {}",
		"tuple expression":            "func bad() throws(ParseError, OtherError) {}",
		"function parameter type":     "func bad(body: () throws(ParseError) -> Void) {}",
	} {
		t.Run(name, func(t *testing.T) {
			source := "enum ParseError: Error { case invalid }\n" + body + "\nfunc adjacent() {}\n"
			model, ok := Parse("Modern.swift", source)
			if !ok || model.Parsed || len(model.Errors) == 0 || model.Errors[0].Line != 2 ||
				model.Source != source || model.Element("bad") != nil {
				t.Fatalf("expected original positioned syntax error for %s: %+v", body, model)
			}
		})
	}
}
