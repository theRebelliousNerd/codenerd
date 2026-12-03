package codemodel

import "testing"

func TestMangleFingerprintPreservesLiteralBytes(t *testing.T) {
	for _, fixture := range []struct{ name, before, after string }{
		{"quoted", `metric("two  spaces").`, `metric("two spaces").`},
		{"bytes", `metric(b"two  spaces").`, `metric(b"two spaces").`},
		{"long and unicode", "metric(`é two\n   spaces`).", "metric(`é two\n  spaces`)."},
		{"token boundaries", `metric(1.25).`, `metric(1 .25).`},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			if Fingerprint(LangMangle, fixture.before) == Fingerprint(LangMangle, fixture.after) {
				t.Errorf("fingerprint lost a lexical difference between %q and %q", fixture.before, fixture.after)
			}
		})
	}
}

func TestMangleStructureFingerprintPreservesOriginalLiteralCarriageReturn(t *testing.T) {
	const a = "Decl text(Value) descr [doc(`é\r\nline`)].\r\n"
	const b = "Decl text(Value) descr [doc(`é\nline`)].\n"
	left := ParseMangleForStructure("fixture.mg", a)
	right := ParseMangleForStructure("fixture.mg", b)
	if !left.Parsed || !right.Parsed || len(left.Elements) != 1 || len(right.Elements) != 1 {
		t.Fatalf("expected valid declaration models: %v, %v", left.Err, right.Err)
	}
	if left.MangleStructureFingerprint(&left.Elements[0]) == right.MangleStructureFingerprint(&right.Elements[0]) {
		t.Fatal("normalized model offsets lost CR within the original literal")
	}
	const c = "Decl text(Value) descr [doc(`é\nline`)].\r\n"
	reformatted := ParseMangleForStructure("fixture.mg", c)
	if right.MangleStructureFingerprint(nil) != reformatted.MangleStructureFingerprint(nil) ||
		right.MangleStructureFingerprint(&right.Elements[0]) != reformatted.MangleStructureFingerprint(&reformatted.Elements[0]) {
		t.Fatal("format-only CRLF outside the literal changed a native print")
	}
}

func TestMangleStructureFingerprintBrokenSourceKeepsBytes(t *testing.T) {
	left := ParseMangleForStructure("fixture.mg", "metric( 1")
	right := ParseMangleForStructure("fixture.mg", "metric(1")
	if left.Parsed || right.Parsed || left.MangleStructureFingerprint(nil) == right.MangleStructureFingerprint(nil) {
		t.Fatal("a broken structure was treated as comparable token layout")
	}
}
