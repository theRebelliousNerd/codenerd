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

func TestSwiftGrammarKeepsTypedThrowsParseLimitVisible(t *testing.T) {
	const source = `@attached(member)
public macro Traced() = #externalMacro(module: "Macros", type: "TracedMacro")
enum ParseError: Error { case invalid }
func unsupported() throws(ParseError) { throw .invalid }
func supported() throws {}
`
	model, ok := Parse("Modern.swift", source)
	if !ok || model.Parsed || len(model.Errors) == 0 {
		t.Fatalf("expected positioned typed-throws syntax limitation: %+v", model)
	}
	found := map[string]Kind{}
	for _, declaration := range model.Elements {
		found[declaration.Name] = declaration.Kind
	}
	if found["Traced"] != KindMacro || found["supported"] != KindFunction || found["unsupported"] != "" {
		t.Fatalf("unexpected recovered declaration evidence: %v", found)
	}
}
