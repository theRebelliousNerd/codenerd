package world

import (
	"context"
	"testing"
	"time"

	"codenerd/internal/core"
	"codenerd/internal/specs"
)

const ecmaFixtureBefore = "export function message() { return 'two  spaces'; }\n"
const ecmaFixtureAfter = "export function message() { return 'two spaces'; }\n"

func TestStructureIndexSpecSnapshotECMALiteralWhitespace(t *testing.T) {
	for _, fixture := range []struct{ name, file, before, after string }{
		{"JS string", "src/example.js", ecmaFixtureBefore, ecmaFixtureAfter},
		{"JS regexp", "src/example.js", "export function message() { return /two  spaces/.source; }\n", "export function message() { return /two spaces/.source; }\n"},
		{"JS return ASI", "src/example.js", "export function message() { return 42; }\n", "export function message() { return\n42; }\n"},
		{"TS template", "src/example.ts", "export function message(): string { return `two  spaces`; }\n", "export function message(): string { return `two spaces`; }\n"},
		{"TSX text", "src/example.tsx", "export function message() { return <p>two  spaces</p>; }\n", "export function message() { return <p>two spaces</p>; }\n"},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			stamp := time.Now().Add(-time.Hour)
			root := specWorkspace(t, map[string]string{fixture.file: fixture.before}, stamp, stamp)
			index := NewStructureIndex(root)
			snapshot := func() map[string]string {
				t.Helper()
				elements, _, _, _, err := index.SpecSnapshot(context.Background(), nil)
				if err != nil {
					t.Fatal(err)
				}
				prints := make(map[string]string, len(elements))
				for _, element := range elements {
					prints[element.Ref] = element.Fingerprint
				}
				return prints
			}
			before := snapshot()
			writeSpecFile(t, root, fixture.file, fixture.after, stamp, stamp)
			after := snapshot()
			for _, ref := range []string{"src.message", fixture.file + ":header"} {
				if before[ref] == "" || after[ref] == "" || before[ref] == after[ref] {
					t.Errorf("native edit shared its public %s fingerprint: %q → %q", ref, before[ref], after[ref])
				}
			}
		})
	}
}

func TestSpecECMAFingerprintVersionRetainsHistoricalConfirmation(t *testing.T) {
	for _, changedSpec := range []bool{false, true} {
		name := "unchanged spec"
		if changedSpec {
			name = "changed spec"
		}
		t.Run(name, func(t *testing.T) {
			const codeFile = "src/example.js"
			const doc = "Docs/guide.md"
			const guide = "# Guide\n\n## Message\nThe return value of `src/example.js:message`.\n"
			const legacyPrint = "2e0bc4255c600010"
			link := specs.LinkKey{Spec: doc + ":Guide > Message", Code: "src.message"}
			row := link.Spec + "|" + link.Code
			stamp := time.Now().Add(-time.Hour)
			root := specWorkspace(t, map[string]string{codeFile: ecmaFixtureBefore, doc: guide}, stamp, stamp)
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
				res, err := scanner.Refresh(context.Background(), root, nil, kernel, IncrementalOptions{})
				if err != nil || res == nil || !res.SpecMeasured {
					t.Fatalf("spec scan: %v, %v", res, err)
				}
			}
			scan()
			store := specs.OpenStore(root)
			_, err = store.Update(func(old specs.Confirmations) (specs.Confirmations, error) {
				confirmation, ok := old[link]
				if !ok {
					t.Fatalf("fixture did not produce its ordinary link: %v", old)
				}
				confirmation.CodeFingerprint = legacyPrint
				old[link] = confirmation
				return old, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if changedSpec {
				writeSpecFile(t, root, doc, guide+"Independent editorial revision.\n", stamp, stamp)
			}
			scanner = NewScanner()
			scan()
			persisted, err := store.Load()
			if err != nil || persisted[link].CodeFingerprint != legacyPrint || !hasRow(factRows(t, kernel, "spec_drift"), row) {
				t.Fatalf("historical JS confirmation was not retained as drift: %+v, %v", persisted[link], err)
			}
			if _, err := NewSpecLinkConfirmer(kernel, root).ConfirmSpecLink(link.Spec, link.Code); err != nil {
				t.Fatal(err)
			}
			persisted, err = store.Load()
			if err != nil || persisted[link].CodeFingerprint == "" || persisted[link].CodeFingerprint == legacyPrint ||
				hasRow(factRows(t, kernel, "spec_drift"), row) {
				t.Fatalf("explicit review did not persist the new fingerprint: %+v, %v", persisted[link], err)
			}
			writeSpecFile(t, root, codeFile, ecmaFixtureAfter, stamp, stamp)
			scan()
			if !hasRow(factRows(t, kernel, "spec_drift"), row) {
				t.Fatal("later JS literal change shared the confirmed fingerprint")
			}
			writeSpecFile(t, root, doc, guide+"This is the next paired revision.\n", stamp, stamp)
			scan()
			if hasRow(factRows(t, kernel, "spec_drift"), row) {
				t.Fatal("ordinary edits on both sides no longer reconcile comparable fingerprints")
			}
		})
	}
}
