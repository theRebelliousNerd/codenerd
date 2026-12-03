package codemodel

import (
	"strings"
	"testing"
)

func TestPythonRecoveryKeepsWrittenSiblingsAndLocatesMissingTokens(t *testing.T) {
	source := "def kept() -> int: ...\n\ndef unfinished(value = \"é\":\n    pass\n\ndef after() -> str: ...\n"
	diagnosticOffset := strings.Index(source, "\":") + 1
	expectedColumn := 1 + diagnosticOffset - strings.Index(source, "def unfinished")
	for _, path := range []string{"partial.py", "interface.pyi"} {
		t.Run(path, func(t *testing.T) {
			f, ok := Parse(path, strings.ReplaceAll(source, "\n", "\r\n"))
			if !ok || f.Parsed || len(f.Errors) != 1 || f.Err == nil {
				t.Fatalf("recoverable Python source needs one diagnostic: %+v", f)
			}
			if err := f.Errors[0]; err.Line != 3 || err.Column != expectedColumn || err.Msg != "missing )" {
				t.Fatalf("diagnostic = %+v, want line 3 byte column %d", err, expectedColumn)
			}
			point := f.Element("syntax_error")
			if point == nil || point.Start != diagnosticOffset || point.End != diagnosticOffset {
				t.Fatalf("missing token must have its exact zero-width insertion point, element=%+v", point)
			}
			for _, name := range []string{"kept", "after"} {
				if e := f.Element(name); e == nil || e.Kind != KindFunction {
					t.Errorf("clean sibling %s vanished: %+v", name, e)
				}
			}
			if f.Element("unfinished") != nil {
				t.Fatal("a recovered header appeared as an ordinary function")
			}
		})
	}
}

func TestPythonRecoveryDistinguishesMissingSuitesAndBodyErrors(t *testing.T) {
	for _, tc := range []struct {
		name, source, expectedMessage string
	}{
		{"empty suite", "def broken():\n    # no statement\n", "expected a Python suite"},
		{"body error", "def broken():\n    return (1 + )\n", "syntax error"},
		{"bad class owner", "class Broken(Base:\n    def nested(self): ...\n", "missing )"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, _ := Parse("partial.py", tc.source+"\ndef sibling(): ...\n")
			if f.Parsed || len(f.Errors) != 1 || f.Errors[0].Msg != tc.expectedMessage {
				t.Fatalf("syntax diagnostic = %+v, parsed=%v", f.Errors, f.Parsed)
			}
			if f.Element("sibling") == nil || len(f.Lookup("broken")) != 0 ||
				len(f.Lookup("Broken")) != 0 || len(f.Lookup("nested")) != 0 {
				t.Fatalf("model must expose the valid sibling without invalid editable spans: %+v", f.Elements)
			}
		})
	}
}
