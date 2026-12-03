package codemodel

import "testing"

func TestPythonFingerprintPreservesNativeLiteralTokens(t *testing.T) {
	for _, tc := range []struct{ name, before, after string }{
		{"ordinary", "x = 'two  spaces'\n", "x = 'two spaces'\n"},
		{"raw escape", "x = r'\\n  text'\n", "x = r'\\n text'\n"},
		{"escaped quote", "x = 'a\\'  b'\n", "x = 'a\\' b'\n"},
		{"triple quoted", "x = '''first\n\nsecond'''\n", "x = '''first\nsecond'''\n"},
		{"formatted string", "x = f'{name}  text'\n", "x = f'{name} text'\n"},
		{"bytes", "x = b'a  b'\n", "x = b'a b'\n"},
		{"comment directive", "x = item  # type: ignore[assignment]\n", "x = item  # type: ignore [assignment]\n"},
		{"different physical statement layout", "if enabled:\n    first()\n    second()\n", "if enabled:\n    first()\nsecond()\n"},
		{"unclosed string", "x = 'two spaces", "x = 'two  spaces"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if Fingerprint(LangPython, tc.before) == Fingerprint(LangPython, tc.after) {
				t.Fatalf("distinct Python source shares its fingerprint: %q vs %q", tc.before, tc.after)
			}
		})
	}
	for _, tc := range []struct{ before, after string }{
		{"x = (a + b)  # keep\n", "x=(a+b) # keep\n"},
		{"def f():\n    return 'two  spaces'\n", "def f():  \r\n\r\n    return  'two  spaces'"},
	} {
		if Fingerprint(LangPython, tc.before) != Fingerprint(LangPython, tc.after) {
			t.Errorf("ordinary Python layout changed its fingerprint: %q vs %q", tc.before, tc.after)
		}
	}
}
