package codedom_test

import (
	"strings"
	"testing"
)

func TestRegisteredPythonReaderReportsRecoveredSyntax(t *testing.T) {
	reg, _ := structWorkspace(t, map[string]string{
		"partial.pyi": "def kept() -> int: ...\n\ndef unfinished(:\n    pass\n",
	})
	listing := run(t, reg, "get_elements", map[string]any{"path": "partial.pyi"})
	for _, want := range []string{"DOES NOT PARSE", "syntax error at line 3:16: missing )", "kept", "syntax_error", "partial Python declaration evidence"} {
		if !strings.Contains(listing, want) {
			t.Errorf("registered reader missing %q in\n%s", want, listing)
		}
	}
	if strings.Contains(listing, "unfinished") {
		t.Errorf("registered reader published a recovered header:\n%s", listing)
	}
}
