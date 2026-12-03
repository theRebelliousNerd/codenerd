package world

import (
	"context"
	"testing"
	"time"

	"codenerd/internal/core"
	"codenerd/internal/specs"
)

const pythonFingerprintFixturePath = "src/example.py"
const pythonFingerprintSource = "def message():\n    return 'two  spaces'\n"
const pythonFingerprintEdited = "def message():\n    return 'two spaces'\n"

func TestStructureIndexSpecSnapshotPythonLiteralWhitespace(t *testing.T) {
	stamp := time.Now().Add(-time.Hour)
	root := specWorkspace(t, map[string]string{pythonFingerprintFixturePath: pythonFingerprintSource}, stamp, stamp)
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
	writeSpecFile(t, root, pythonFingerprintFixturePath, pythonFingerprintEdited, stamp, stamp)
	after := snapshot()
	for _, ref := range []string{"src.message", pythonFingerprintFixturePath + ":header"} {
		if before[ref] == "" || after[ref] == "" || before[ref] == after[ref] {
			t.Errorf("Python return value changed but public %s fingerprint did not: %q → %q", ref, before[ref], after[ref])
		}
	}
}

func TestSpecPythonFingerprintVersionRetainsHistoricalConfirmation(t *testing.T) {
	for _, changedSpec := range []bool{false, true} {
		name := "unchanged spec"
		if changedSpec {
			name = "changed spec"
		}
		t.Run(name, func(t *testing.T) {
			const doc = "Docs/guide.md"
			const guide = "# Guide\n\n## Message\nThe return value of `src/example.py:message`.\n"
			// SHA-256/64 of the prior Python layout-folded declaration.
			const legacyPrint = "ccae42fd6ef54aa9"
			link := specs.LinkKey{Spec: doc + ":Guide > Message", Code: "src.message"}
			row := link.Spec + "|" + link.Code
			stamp := time.Now().Add(-time.Hour)
			root := specWorkspace(t, map[string]string{pythonFingerprintFixturePath: pythonFingerprintSource, doc: guide}, stamp, stamp)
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
				c, ok := old[link]
				if !ok {
					t.Fatalf("fixture did not produce its link: %v", old)
				}
				c.CodeFingerprint = legacyPrint
				old[link] = c
				return old, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if changedSpec {
				writeSpecFile(t, root, doc, guide+"An independent revision to this guide.\n", stamp, stamp)
			}
			scanner = NewScanner()
			scan()
			persisted, err := store.Load()
			if err != nil || persisted[link].CodeFingerprint != legacyPrint || !hasRow(factRows(t, kernel, "spec_drift"), row) {
				t.Fatalf("historical Python confirmation was not retained as drift: %+v, %v", persisted[link], err)
			}
			if _, err := NewSpecLinkConfirmer(kernel, root).ConfirmSpecLink(link.Spec, link.Code); err != nil {
				t.Fatal(err)
			}
			persisted, err = store.Load()
			if err != nil || persisted[link].CodeFingerprint == "" || persisted[link].CodeFingerprint == legacyPrint ||
				hasRow(factRows(t, kernel, "spec_drift"), row) {
				t.Fatalf("explicit review did not persist current Python fingerprint and clear drift: %+v, %v", persisted[link], err)
			}
			writeSpecFile(t, root, pythonFingerprintFixturePath, pythonFingerprintEdited, stamp, stamp)
			scan()
			if !hasRow(factRows(t, kernel, "spec_drift"), row) {
				t.Fatal("later Python literal change reused the confirmed fingerprint")
			}
			writeSpecFile(t, root, doc, guide+"This is the next paired revision.\n", stamp, stamp)
			scan()
			if hasRow(factRows(t, kernel, "spec_drift"), row) {
				t.Fatal("ordinary edits on both sides no longer reconcile comparable fingerprints")
			}
		})
	}
}
