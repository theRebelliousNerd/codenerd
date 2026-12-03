package codemodel

import (
	"slices"
	"sort"
	"strings"
	"testing"
)

func TestImportAssemblyMatchesDescendingSplice(t *testing.T) {
	const raw = "abcd\r\nefgh\r\nijkl\r\nmnop\r\n"
	cases := map[string][]importEdit{
		"none":                  nil,
		"disjoint-and-unsorted": {{start: 12, end: 18}, {start: 3, end: 3, text: "→"}, {start: 6, end: 12}},
		"same-position":         {{start: 6, end: 6, text: "std\r\n"}, {start: 6, end: 12}, {start: 6, end: 6, text: "other\r\n"}},
		"start-and-end":         {{start: 0, end: 6}, {start: 24, end: 24, text: "tail\r\n"}, {start: 0, end: 0, text: "header\r\n"}},
	}
	for name, edits := range cases {
		t.Run(name, func(t *testing.T) {
			legacy := slices.Clone(edits)
			sort.SliceStable(legacy, func(i, j int) bool {
				if legacy[i].start != legacy[j].start {
					return legacy[i].start > legacy[j].start
				}
				return legacy[i].end > legacy[j].end
			})
			want := raw
			for _, edit := range legacy {
				want = want[:edit.start] + edit.text + want[edit.end:]
			}
			if got, ok := applyImportEdits(raw, edits); !ok || got != want {
				t.Fatalf("assembly = %q accepted=%v, legacy = %q", got, ok, want)
			}
		})
	}
}

func TestDeriveImports_MixedBatchPreservesCgoAndComments(t *testing.T) {
	const header = `// Licensed fixture.
package fixture

// C preamble stays immediately above its import.
import "C"

import (
	// Drop the old standard group entirely.
	"strings" // removed

	"example.com/project/keep" // retained
)

`
	before := ParseGo("fixture.go", header+`func work() { _, _ = strings.ToLower("X"), keep.Value }
`)
	afterCRLF := strings.ReplaceAll(header+`func work() { _, _, _ = keep.Value, strconv.Itoa(1), added.Value }
`, "\n", "\r\n")
	after := ParseGo("fixture.go", afterCRLF)
	res := fakeResolver{"strconv": "strconv", "added": "example.com/project/added"}
	got, changed, err := DeriveImports(before, after, res)
	if err != nil || len(changed.Notes) != 0 || !slices.Equal(changed.Removed, []string{"strings"}) || len(changed.Added) != 2 {
		t.Fatalf("mixed import edit: %+v, err=%v", changed, err)
	}
	if !strings.Contains(got, "// C preamble stays immediately above its import.\nimport \"C\"\n") ||
		!strings.Contains(got, "\"example.com/project/keep\" // retained") ||
		strings.Contains(got, "Drop the old") || strings.Contains(got, "\r") ||
		!strings.HasSuffix(got, after.Text(after.Element("work"))+"\n") {
		t.Fatalf("mixed rewrite changed retained source or left removed text:\n%s", got)
	}
	reparsed := ParseGo("fixture.go", got)
	if !reparsed.Parsed || len(reparsed.Imports) != 4 {
		t.Fatalf("mixed rewritten imports = %v, parse error %v", reparsed.Imports, reparsed.Err)
	}
}

func TestImportAssemblyRefusesConflictingOffsets(t *testing.T) {
	const source = "abcdef"
	for _, edits := range [][]importEdit{
		{{start: 0, end: 4}, {start: 3, end: 6}},
		{{start: 3, end: 3, text: "inside"}, {start: 0, end: 4}},
	} {
		if got, ok := applyImportEdits(source, edits); ok || got != source {
			t.Fatalf("conflicting edits returned %q, accepted=%v", got, ok)
		}
	}
}
func TestDeriveImports_LeavesSharedLineAlone(t *testing.T) {
	for _, declaration := range []string{
		`import "strings"; import "fmt"`,
		`import (
	"strings"; "bytes"; "fmt"
)`,
	} {
		t.Run(declaration, func(t *testing.T) {
			header := "package fixture\n\n" + declaration + "\n\n"
			originalBody := "func work() { _, _ = strings.ToLower(\"X\"), fmt.Sprint(1) }\n"
			if strings.Contains(declaration, `"bytes"`) {
				originalBody += "var _ = bytes.Compare\n"
			}
			before := ParseGo("fixture.go", header+originalBody)
			after := ParseGo("fixture.go", header+"func work() { _ = fmt.Sprint(1) }\n")
			if !before.Parsed || !after.Parsed {
				t.Fatalf("shared-line fixture must parse: %v, %v", before.Err, after.Err)
			}
			got, report, err := DeriveImports(before, after, fakeResolver{})
			if err != nil || got != after.Source || len(report.Removed) != 0 ||
				len(report.Notes) != 1 || !strings.Contains(report.Notes[0], "imports were left as they were") {
				t.Fatalf("expected the existing import-refusal result for shared-line edits, report=%+v err=%v\n%s", report, err, got)
			}
		})
	}
}

func TestDeriveImports_ReplacesEntireDeclarationAtInsertionOffset(t *testing.T) {
	const source = "package fixture\nimport \"strings\"\n\n"
	before := ParseGo("fixture.go", source+`func work() { _ = strings.ToLower("X") }
`)
	after := ParseGo("fixture.go", source+`func work() { _ = fmt.Sprint(1) }
`)
	got, report, err := DeriveImports(before, after, fakeResolver{"fmt": "fmt"})
	if err != nil || !slices.Equal(report.Removed, []string{"strings"}) || !slices.Equal(report.Added, []string{"fmt"}) {
		t.Fatalf("replace package import: report=%+v err=%v", report, err)
	}
	want := "package fixture\n\nimport \"fmt\"\n\nfunc work() { _ = fmt.Sprint(1) }\n"
	if got != want {
		t.Fatalf("rewrite = %q, want %q", got, want)
	}
}
