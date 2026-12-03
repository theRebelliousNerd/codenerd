package codemodel

import (
	"fmt"
	"strings"
	"testing"
)

// batchImportEdit builds both sides of a Go edit that removes many selectors
// below a generated, licensed header. Each removed import has its own comment.
func batchImportEdit(n int) (*File, *File) {
	var src strings.Builder
	for i := range 512 {
		fmt.Fprintf(&src, "// License notice %03d — copyright and redistribution terms.\n", i)
	}
	src.WriteString("\npackage fixture\n\nimport (\n\t\"fmt\" // retained dependency\n")
	for i := range n {
		fmt.Fprintf(&src, "\t// Remove dependency %d.\n\tp%04d \"example.com/project/p%04d\" // remove this comment too\n", i, i, i)
	}
	src.WriteString(")\n\nfunc kept() string { return fmt.Sprint(\"kept\") }\n")
	after := src.String()
	src.WriteString("\nfunc removed() {\n")
	for i := range n {
		fmt.Fprintf(&src, "\t_ = p%04d.Value\n", i)
	}
	src.WriteString("}\n")
	return ParseGo("fixture.go", src.String()), ParseGo("fixture.go", after)
}

func TestDeriveImports_RemovesLargeBatchAfterLongHeader(t *testing.T) {
	const n = 512
	before, after := batchImportEdit(n)
	if !before.Parsed || !after.Parsed {
		t.Fatalf("fixture must parse, before %v, after %v", before.Err, after.Err)
	}
	got, report, err := DeriveImports(before, after, fakeResolver{})
	if err != nil || len(report.Removed) != n || len(report.Added) != 0 || len(report.Notes) != 0 {
		t.Fatalf("derive: removed=%d added=%v notes=%v err=%v", len(report.Removed), report.Added, report.Notes, err)
	}
	rewritten := ParseGo("fixture.go", got)
	if !rewritten.Parsed || len(rewritten.Imports) != 1 || rewritten.Imports[0].Path != "fmt" {
		t.Fatalf("unexpected imports after edit: %v, parse error %v", rewritten.Imports, rewritten.Err)
	}
	if strings.Count(got, "// License notice") != 512 || !strings.Contains(got, "// retained dependency") ||
		strings.Contains(got, "Remove dependency") || strings.Contains(got, "remove this comment too") {
		t.Fatal("batch edit did not preserve the retained header and remove the dropped import comments")
	}
	if rewritten.Text(rewritten.Element("kept")) != after.Text(after.Element("kept")) {
		t.Fatal("batch import edit changed the body of the retained function")
	}
}
