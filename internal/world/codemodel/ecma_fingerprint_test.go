package codemodel

import "testing"

func TestECMAFingerprintPreservesLiteralsAndASIBoundaries(t *testing.T) {
	for _, tc := range []struct{ name, lang, before, after string }{
		{"JS string", LangJavaScript, `function f(){ return "two  spaces"; }`, `function f(){ return "two spaces"; }`},
		{"JS template", LangJavaScript, "function f(){ return `two  spaces ${42}`; }", "function f(){ return `two spaces ${42}`; }"},
		{"JS regexp", LangJavaScript, `function f(){ return /two  spaces/.source; }`, `function f(){ return /two spaces/.source; }`},
		{"JS return ASI", LangJavaScript, "function f(){ return 42; }", "function f(){ return\n42; }"},
		{"JS unicode ASI", LangJavaScript, "function f(){ return 42; }", "function f(){ return\u202842; }"},
		{"JS block comment ASI", LangJavaScript, "function f(){ return /* text */ 42; }", "function f(){ return /*\ntext */ 42; }"},
		{"TS string", LangTypeScript, `function f(): string { return "two  spaces"; }`, `function f(): string { return "two spaces"; }`},
		{"TSX text", LangTSX, `function f(){ return <p>two  spaces</p>; }`, `function f(){ return <p>two spaces</p>; }`},
		{"TSX interelement text", LangTSX, `function f(){ return <p><b />  <b /></p>; }`, `function f(){ return <p><b /> <b /></p>; }`},
		{"TSX generic", LangTSX, `const f = <T,>(x: T) => "two  spaces";`, `const f = <T,>(x: T) => "two spaces";`},
		{"malformed", LangJavaScript, `function f(){ return "two  spaces;`, `function f(){ return "two spaces;`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if Fingerprint(tc.lang, tc.before) == Fingerprint(tc.lang, tc.after) {
				t.Fatalf("distinct native sources share a fingerprint: %q vs %q", tc.before, tc.after)
			}
		})
	}
	for _, tc := range []struct{ lang, before, after string }{
		{LangJavaScript, "function f(){\n  return 42;\n}", "function f() {\n\n    return  42 ; \n}\n"},
		{LangTypeScript, "function f():number { return 42; }", "function f() : number {return 42 ;}"},
		{LangTSX, "function f(){return <p>two  spaces</p>;}", "function f() { return  <p>two  spaces</p> ; }"},
	} {
		if Fingerprint(tc.lang, tc.before) != Fingerprint(tc.lang, tc.after) {
			t.Errorf("ordinary outside-token spacing changed the fingerprint: %q vs %q", tc.before, tc.after)
		}
	}
}
