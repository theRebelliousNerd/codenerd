package specs

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"codenerd/internal/world/codemodel"
)

func TestScanDocKeepsOwnedFingerprintsAndCitationOrder(t *testing.T) {
	const prelude = "Before internal/pkg/prelude.go:Ignore\n\n" +
		"```go\ninternal/pkg/intro.go:Ignore\n```\n\n"
	const guide = "See internal/pkg/ref.go:Guide.\n\n" +
		"````go\n## Fake heading\n```\n<!-- implements: internal/pkg/ref.go:Hidden -->\n````\n" +
		"~~~go\ninternal/pkg/ref.go:Consecutive\n~~~\n" +
		"<!-- implements: internal/pkg/ref.go:After -->\n\n"
	const setup = "Use internal/pkg/ref.go:Setup.\n\n"
	const linux = "Use internal/pkg/ref.go:Linux.\n\n"
	const again = "Use internal/pkg/ref.go:Again.\n\n"
	const tail = "Use internal/pkg/ref.go:Tail.\n\n" +
		"~~~go\n## Hidden to EOF\ninternal/pkg/ref.go:Unclosed\n"
	const source = prelude + "# Guide\n" + guide + "## Setup\n" + setup +
		"### Linux\n" + linux + "## Setup\n" + again + "Tail\n====\n" + tail
	const path = "Docs/ranges.md"
	lex := CodeLexer([]string{"internal"})
	scan := ScanDoc(path, source, lex)
	want := []struct {
		key, own string
	}{
		{"Guide", guide},
		{"Guide > Setup", setup},
		{"Guide > Setup > Linux", linux},
		{"Guide > Setup#2", again},
		{"Tail", tail},
	}
	if len(scan.Sections) != len(want) {
		t.Fatalf("sections: %+v", scan.Sections)
	}
	for i, expected := range want {
		got := scan.Sections[i]
		print := codemodel.Fingerprint(codemodel.LangMarkdown, expected.own)
		if got.Key != expected.key || got.Ref != path+":"+expected.key || got.Fingerprint != print {
			t.Errorf("section %d: %+v, want key %q and fingerprint %s", i, got, expected.key, print)
		}
	}
	wantCites := []struct {
		key, symbol string
		relation    Relation
	}{
		{"Guide", "Guide", RelCites},
		{"Guide", "After", RelImplements},
		{"Guide > Setup", "Setup", RelCites},
		{"Guide > Setup > Linux", "Linux", RelCites},
		{"Guide > Setup#2", "Again", RelCites},
		{"Tail", "Tail", RelCites},
	}
	if len(scan.Cites) != len(wantCites) {
		t.Fatalf("citations: %+v", scan.Cites)
	}
	for i, expected := range wantCites {
		got := scan.Cites[i]
		if got.Section != expected.key || got.Symbol != expected.symbol ||
			got.Relation != expected.relation || got.Path != "internal/pkg/ref.go" {
			t.Errorf("citation %d: %+v, want %+v", i, got, expected)
		}
	}
	if scan.Model.Source != "" {
		t.Fatal("document retained its source after scanning")
	}
	changed := ScanDoc(path, strings.Replace(source, ":Hidden -->", ":Changed -->", 1), lex)
	if !reflect.DeepEqual(changed.Cites, scan.Cites) {
		t.Errorf("changing an example altered citations: %+v", changed.Cites)
	}
	for i, before := range scan.Sections {
		different := before.Fingerprint != changed.Sections[i].Fingerprint
		if different != (i == 0) {
			t.Errorf("fingerprint changed = %t for %s after editing a Guide example", different, before.Key)
		}
	}
	if got, ok := SectionText(path, source, "Guide"); !ok ||
		got != "See internal/pkg/ref.go:Guide. <!-- implements: internal/pkg/ref.go:After -->" {
		t.Errorf("Guide excerpt: %q, %t", got, ok)
	}
	if got, ok := SectionText(path, source, "Tail"); !ok || got != "Use internal/pkg/ref.go:Tail." {
		t.Errorf("Tail excerpt: %q, %t", got, ok)
	}
}

func BenchmarkScanDoc(b *testing.B) {
	for _, fixture := range []struct {
		name             string
		headings, fences int
	}{
		{"ordinary", 12, 2},
		{"many_headings", 1500, 2},
		{"many_fences", 1, 1000},
	} {
		b.Run(fixture.name, func(b *testing.B) {
			var doc strings.Builder
			for i := range fixture.headings {
				fmt.Fprintf(&doc, "%s Heading %d\n\n", strings.Repeat("#", i%4+1), i)
				doc.WriteString("A prose citation to internal/pkg/ref.go:Read.\n\n")
				for range fixture.fences {
					doc.WriteString("```go\ninternal/pkg/ref.go:Hidden\n```\n\nPlain prose between fences.\n\n")
				}
			}
			source := doc.String()
			lex := CodeLexer([]string{"internal"})
			b.ReportAllocs()
			b.SetBytes(int64(len(source)))
			for b.Loop() {
				ScanDoc("Docs/perf.md", source, lex)
			}
		})
	}
}
