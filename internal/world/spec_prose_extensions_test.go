package world

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"codenerd/internal/core"
	"codenerd/internal/specs"
)

func TestSpecProseRegisteredSuffixesReachTheStore(t *testing.T) {
	const doc = "Docs/guide.md"
	var guide strings.Builder
	guide.WriteString("# Guide\n\n## Declarations\n")
	fixtures := []struct {
		file, source, symbol string
	}{
		{"src/Message.kt", "fun message(): String = \"ok\"\n", "message"},
		{"src/message.sample.KTS", "fun message(): String = \"ok\"\n", "message"},
		{"src/message.swift", "func message() -> String { \"ok\" }\n", "message"},
		{"src/message.rb", "def message\n  'ok'\nend\n", "message"},
		{"src/message.php", "<?php\nfunction message(): string { return 'ok'; }\n", "message"},
		{"src/message.bash", "message() { printf '%s' ok; }\n", "message"},
		{"src/message.sql", "CREATE TABLE message (id INTEGER);\n", "message"},
		{"src/message.scala", "def message(): String = \"ok\"\n", "message"},
		{"src/message.lua", "function message() return 'ok' end\n", "message"},
		{"src/message.R", "message <- function() 'ok'\n", "message"},
		{"src/message.PS1", "function Message { 'ok' }\n", "Message"},
		{"src/other.psm1", "function Message { 'ok' }\n", "Message"},
		{"src/legacy.C", "int message() { return 1; }\n", "message"},
	}
	files := map[string]string{"src/notes.md": "# Message\n", "src/unmodeled.sh": "message() { :; }\n"}
	var wanted []specs.LinkKey
	for _, fixture := range fixtures {
		files[fixture.file] = fixture.source
		fmt.Fprintf(&guide, "The declaration is `%s:%s`.\n", fixture.file, fixture.symbol)
		wanted = append(wanted, specs.LinkKey{Spec: doc + ":Guide > Declarations", Code: fixture.file + ":" + fixture.symbol})
	}
	guide.WriteString("\n## Annotation\n<!-- implements: src/Message.kt:message -->\n")
	wanted = append(wanted, specs.LinkKey{Spec: doc + ":Guide > Annotation", Code: "src/Message.kt:message"})
	guide.WriteString("\n## Exclusions\n" +
		"`src/message.swift.bak:message` `src/message.rb..backup:message` `src/notes.md:Message` `src/unmodeled.sh:message`.\n" +
		"`SRC/message.swift:message` `unknown/src/message.swift:message` `https://example.test/src/message.swift:message` `src/x/../message.swift:message`.\n" +
		"<!-- example: `src/message.php:message` -->\n" +
		"```markdown\n`src/message.php:message`\n```\n")
	files[doc] = guide.String()
	stamp := time.Now().Add(-time.Hour)
	root := specWorkspace(t, files, stamp, stamp)
	kernel, err := core.NewRealKernelWithWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}
	store := specs.OpenStore(root)
	for range 2 {
		result, err := NewScanner().Refresh(context.Background(), root, nil, kernel, IncrementalOptions{})
		if err != nil || result == nil || !result.SpecMeasured {
			t.Fatalf("spec refresh did not measure: %+v, %v", result, err)
		}
		persisted, err := store.Load()
		if err != nil {
			t.Fatal(err)
		}
		if len(persisted) != len(wanted) {
			t.Errorf("persisted %d confirmations, want %d, keys %v", len(persisted), len(wanted), persisted.Keys())
		}
		rows := factRows(t, kernel, "spec_link")
		for i, w := range wanted {
			if c, ok := persisted[w]; !ok || c.CodeFingerprint == "" {
				t.Errorf("missing observed confirmation for %v", w)
			}
			provenance := "/cites|/doc_citation"
			if i == len(fixtures) {
				provenance = "/implements|/annotation"
			}
			if row := w.Spec + "|" + w.Code + "|" + provenance; !hasRow(rows, row) {
				t.Errorf("missing observed spec_link %s", row)
			}
		}
		for _, row := range rows {
			if strings.Contains(row, "Guide > Exclusions") {
				t.Errorf("excluded path became a link: %s", row)
			}
		}
	}
}
