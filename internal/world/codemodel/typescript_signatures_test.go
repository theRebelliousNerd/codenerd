package codemodel

import (
	"strings"
	"testing"
)

func TestTypeScriptSignatureEvidence(t *testing.T) {
	const source = "// café\nexport declare function load(x: number): number;\nexport declare function load(x: string): string;\ndeclare namespace Library { function read(): string; }\ndeclare module \"fixture\" { export function stream(): void; }\n"
	for _, path := range []string{"index.d.ts", "index.d.mts", "index.d.cts"} {
		m, ok := Parse(path, source)
		if !ok || !m.Parsed {
			t.Fatalf("%s: %v", path, m.Err)
		}
		for key, expected := range map[string]string{
			"signature load":               "export declare function load(x: number): number;",
			"signature load#2":             "export declare function load(x: string): string;",
			"signature Library.read":       "function read(): string;",
			"signature \"fixture\".stream": "export function stream(): void;",
		} {
			element := m.Element(key)
			if element == nil || element.Kind != KindFunctionSignature || !strings.HasSuffix(m.Text(element), expected) ||
				m.Source[element.NameStart:element.NameEnd] != element.Name || element.Revision != Revision(m.Text(element)) {
				t.Fatalf("%s %q: %+v", path, key, element)
			}
			if _, err := RenameSites(m, key, nil); err == nil {
				t.Fatalf("%q gained rename authority", key)
			}
		}
	}
}

func TestTypeScriptOverloadKeepsImplementationIdentity(t *testing.T) {
	const source = "export function format(x: string): string;\nexport function format(x: number): string;\nexport function format(x: string | number) { return String(x); }\n"
	model, ok := Parse("index.tsx", source)
	if !ok || !model.Parsed || model.Element("format") == nil || model.Element("format").Kind != KindFunction ||
		model.Element("signature format") == nil || model.Element("signature format#2") == nil {
		t.Fatalf("implementation and overloads did not remain distinct: %+v", model)
	}
	if _, err := RenameSites(model, "format", nil); err == nil {
		t.Fatal("renaming only the implementation would strand its overloads")
	}
}
