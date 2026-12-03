package world

import (
	"context"
	"strings"
	"testing"
	"time"

	"codenerd/internal/core"
	"codenerd/internal/mangle"
	"codenerd/internal/specs"
)

const mangleFingerprintFixturePath = "src/example.mg"
const mangleFingerprintSource = `Decl show_message(Value) descr [doc("two  spaces")] bound [/string].
Decl message(Value) bound [/string].
message("two  spaces").
show_message("two  spaces") :- message("two  spaces").
`

func TestStructureIndexSpecSnapshotMangleLiteralWhitespace(t *testing.T) {
	stamp := time.Now().Add(-time.Hour)
	root := specWorkspace(t, map[string]string{mangleFingerprintFixturePath: mangleFingerprintSource}, stamp, stamp)
	index := NewStructureIndex(root)
	snapshot := func() map[string]string {
		t.Helper()
		elements, _, _, _, err := index.SpecSnapshot(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		values := make(map[string]string, len(elements))
		for _, element := range elements {
			values[element.Ref] = element.Fingerprint
		}
		return values
	}
	assertResult := func(source, expected string) {
		t.Helper()
		engine, err := mangle.NewEngine(mangle.DefaultConfig(), nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := engine.LoadSchemaString(source); err != nil {
			t.Fatal(err)
		}
		if err := engine.Evaluate(); err != nil {
			t.Fatal(err)
		}
		got, err := engine.Query(t.Context(), "show_message(Value)")
		if err != nil || got == nil || len(got.Bindings) != 1 || got.Bindings[0]["Value"] != expected {
			t.Fatalf("actual evaluator result = %+v, %v, want %q", got, err, expected)
		}
	}
	assertResult(mangleFingerprintSource, "two  spaces")
	before := snapshot()
	edited := strings.ReplaceAll(mangleFingerprintSource, "two  spaces", "two spaces")
	assertResult(edited, "two spaces")
	writeSpecFile(t, root, mangleFingerprintFixturePath, edited, stamp, stamp)
	after := snapshot()
	for _, ref := range []string{mangleFingerprintFixturePath + ":decl:show_message/1", mangleFingerprintFixturePath + ":header"} {
		if before[ref] == "" || after[ref] == "" || before[ref] == after[ref] {
			t.Errorf("Mangle literal change kept public %s fingerprint: %q -> %q", ref, before[ref], after[ref])
		}
	}
	contentKeyed := 0
	for ref := range before {
		if strings.Contains(ref, ":fact:message/1@") || strings.Contains(ref, ":rule:show_message/1@") {
			contentKeyed++
			if after[ref] != "" {
				t.Errorf("content-keyed statement kept its previous reference %q", ref)
			}
		}
	}
	if contentKeyed != 2 {
		t.Fatalf("expected one fact and one rule reference, got %d", contentKeyed)
	}
	formatted := strings.ReplaceAll(edited, " :- ", "  :-\n   ")
	formatted = strings.Replace(formatted, "Decl show_message(", "  Decl   show_message ( ", 1)
	writeSpecFile(t, root, mangleFingerprintFixturePath, formatted, stamp, stamp)
	formatOnly := snapshot()
	for _, ref := range []string{mangleFingerprintFixturePath + ":decl:show_message/1", mangleFingerprintFixturePath + ":header"} {
		if after[ref] != formatOnly[ref] {
			t.Errorf("layout-only Mangle edit changed %s: %q -> %q", ref, after[ref], formatOnly[ref])
		}
	}
	lines := strings.Split(strings.TrimSuffix(edited, "\n"), "\n")
	lines[0], lines[1] = lines[1], lines[0]
	writeSpecFile(t, root, mangleFingerprintFixturePath, strings.Join(lines, "\n")+"\n", stamp, stamp)
	reordered := snapshot()
	if reordered[mangleFingerprintFixturePath+":header"] == after[mangleFingerprintFixturePath+":header"] ||
		reordered[mangleFingerprintFixturePath+":decl:show_message/1"] != after[mangleFingerprintFixturePath+":decl:show_message/1"] {
		t.Error("statement order was not recorded at the file level independently of the declaration")
	}
}

func TestSpecMangleFingerprintVersionRetainsHistoricalConfirmation(t *testing.T) {
	const doc = "Docs/guide.md"
	const guide = "# Guide\n\n## Message\nThe metadata for `src/example.mg:decl:show_message/1`.\n"
	const legacyPrint = "5cc04f5d96e769fa"
	link := specs.LinkKey{Spec: doc + ":Guide > Message", Code: mangleFingerprintFixturePath + ":decl:show_message/1"}
	row := link.Spec + "|" + link.Code
	stamp := time.Now().Add(-time.Hour)
	root := specWorkspace(t, map[string]string{mangleFingerprintFixturePath: mangleFingerprintSource, doc: guide}, stamp, stamp)
	kernel, err := core.NewRealKernelWithWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}
	scanner := NewScanner()
	var now int64 = 100
	scan := func() {
		t.Helper()
		now += 10
		scanner.specMeasure.now = func() int64 { return now }
		r, err := scanner.Refresh(context.Background(), root, nil, kernel, IncrementalOptions{})
		if err != nil || r == nil || !r.SpecMeasured {
			t.Fatalf("spec scan: %v, %v", r, err)
		}
	}
	scan()
	store := specs.OpenStore(root)
	_, err = store.Update(func(entries specs.Confirmations) (specs.Confirmations, error) {
		confirmation, ok := entries[link]
		if !ok {
			t.Fatalf("fixture did not produce its link: %+v", entries)
		}
		confirmation.CodeFingerprint = legacyPrint
		entries[link] = confirmation
		return entries, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	writeSpecFile(t, root, doc, guide+"A concurrent documentation edit.\n", stamp, stamp)
	scanner = NewScanner()
	scan()
	persisted, err := store.Load()
	if err != nil || persisted[link].CodeFingerprint != legacyPrint || !hasRow(factRows(t, kernel, "spec_drift"), row) {
		t.Fatalf("historical Mangle confirmation was not retained as drift: %+v, %v", persisted[link], err)
	}
	if _, err := NewSpecLinkConfirmer(kernel, root).ConfirmSpecLink(link.Spec, link.Code); err != nil {
		t.Fatal(err)
	}
	persisted, err = store.Load()
	if err != nil || persisted[link].CodeFingerprint == "" || persisted[link].CodeFingerprint == legacyPrint ||
		hasRow(factRows(t, kernel, "spec_drift"), row) {
		t.Fatalf("explicit review did not persist the Mangle fingerprint: %+v, %v", persisted[link], err)
	}
	writeSpecFile(t, root, mangleFingerprintFixturePath, strings.ReplaceAll(mangleFingerprintSource, "two  spaces", "two spaces"), stamp, stamp)
	scan()
	if !hasRow(factRows(t, kernel, "spec_drift"), row) {
		t.Fatal("literal-only change did not publish code drift")
	}
	writeSpecFile(t, root, doc, guide+"A subsequent paired revision.\n", stamp, stamp)
	scan()
	if hasRow(factRows(t, kernel, "spec_drift"), row) {
		t.Fatal("two changes within the same fingerprint version did not reconcile")
	}
}
