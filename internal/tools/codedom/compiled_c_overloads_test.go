package codedom_test

import (
	"strings"
	"testing"
)

func TestCompiledCOverloadRefsSelectOnlyTheNamedDeclaration(t *testing.T) {
	registry, _ := structWorkspace(t, map[string]string{
		"native/pick.hpp": `namespace Work {
int Pick(int value) { return 17; }
int Pick(double value) { return 29; }
}
`,
		"dotnet/Pick.cs": `namespace Work;
class Choice {
  int Pick(int value) => 17;
  int Pick(string value) => 29;
}
`,
	})
	for _, tc := range []struct{ path, key string }{
		{"native/pick.hpp", "Work.Pick"},
		{"dotnet/Pick.cs", "Work.Choice.Pick"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			base := tc.path + ":" + tc.key
			listing := run(t, registry, "get_elements", map[string]any{"path": tc.path})
			for _, ref := range []string{base + "#1", base + "#2"} {
				if !strings.Contains(listing, ref) {
					t.Fatalf("get_elements omitted %s:\n%s", ref, listing)
				}
			}
			if _, err := registry.Execute(t.Context(), "get_element", map[string]any{"ref": base}); err == nil ||
				!strings.Contains(err.Error(), base+"#1") || !strings.Contains(err.Error(), base+"#2") {
				t.Fatalf("ambiguous overload ref did not return both candidates: %v", err)
			}
			second := run(t, registry, "get_element", map[string]any{"ref": base + "#2"})
			if !strings.Contains(second, "29;") || strings.Contains(second, "17;") {
				t.Fatalf("exact overload returned the wrong declaration:\n%s", second)
			}
		})
	}
}
