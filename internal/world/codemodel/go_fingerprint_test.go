package codemodel

import "testing"

func TestGoFingerprintPreservesTokensAndLiteralContent(t *testing.T) {
	for _, test := range []struct{ name, before, after string }{
		{"interpreted", `func Message() string { return "two  spaces" }`, `func Message() string { return "two spaces" }`},
		{"literal whitespace next to punctuation", `func Mark() string { return "[ x ]" }`, `func Mark() string { return "[x]" }`},
		{"raw string", "func Message() string { return `two\nspaces` }", "func Message() string { return `two spaces` }"},
		{"rune", "func Space() rune { return ' ' }", "func Space() rune { return '\t' }"},
		{"compound token", "func F(){ x++ }", "func F(){ x+ + }"},
		{"operator boundary", "func F(){ x <- y }", "func F(){ x < -y }"},
		{"inferred semicolon", "func F(){ x++\ny() }", "func F(){ x++ y() }"},
		{"directive", "//go:noinline\nfunc F() {}", "// go:noinline\nfunc F() {}"},
		{"directive position", "var x int //go:noinline\nfunc F() {}", "var x int\n//go:noinline\nfunc F() {}"},
		{"cgo preamble attachment", "/* preamble */\nimport \"C\"", "/* preamble */\n\nimport \"C\""},
		{"incomplete literal", "var x = \"two spaces", "var x = \"two  spaces"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if Fingerprint(LangGo, test.before) == Fingerprint(LangGo, test.after) {
				t.Fatalf("different Go tokens shared a fingerprint: %q vs %q", test.before, test.after)
			}
		})
	}
	for _, test := range []struct{ before, after string }{
		{"func F(){ x++\ny() }", "func F(){ x++; y(); }"},
		{"var (\nx int\n)", "var (x int)"},
		{"func F() string { return `x\r\ny` }", "func F() string { return `x\ny` }"},
	} {
		if Fingerprint(LangGo, test.before) != Fingerprint(LangGo, test.after) {
			t.Errorf("equivalent token layout changed fingerprint: %q vs %q", test.before, test.after)
		}
	}
}
