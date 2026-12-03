package world

import (
	"context"
	"testing"
	"time"

	"codenerd/internal/core"
	"codenerd/internal/specs"
)

const fingerprintFixtureCode = "package core\n\nfunc Message() string { return \"two  spaces\" }\n"
const fingerprintEditedCode = "package core\n\nfunc Message() string { return \"two spaces\" }\n"
const fingerprintFixturePath = "internal/core/example.go"

func TestStructureIndexSpecSnapshotGoLiteralWhitespace(t *testing.T) {
	stamp := time.Now().Add(-time.Hour)
	root := specWorkspace(t, map[string]string{fingerprintFixturePath: fingerprintFixtureCode}, stamp, stamp)
	index := NewStructureIndex(root)
	snapshot := func() map[string]string {
		t.Helper()
		elements, _, _, _, err := index.SpecSnapshot(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		prints := make(map[string]string, len(elements))
		for _, elem := range elements {
			prints[elem.Ref] = elem.Fingerprint
		}
		return prints
	}
	before := snapshot()
	writeSpecFile(t, root, fingerprintFixturePath, fingerprintEditedCode, stamp, stamp)
	after := snapshot()
	for _, ref := range []string{"internal/core.Message", fingerprintFixturePath + ":header"} {
		if before[ref] == "" || after[ref] == "" || before[ref] == after[ref] {
			t.Errorf("literal value changed but public %s fingerprint did not: %q → %q", ref, before[ref], after[ref])
		}
	}
}

func TestStructureIndexMalformedGoHeaderDoesNotShareValidFingerprint(t *testing.T) {
	const valid = "package core\nfunc F() { call(1) }\n"
	const broken = "package core\nfunc F() { call(1;) }\n"
	stamp := time.Now().Add(-time.Hour)
	root := specWorkspace(t, map[string]string{fingerprintFixturePath: valid}, stamp, stamp)
	index := NewStructureIndex(root)
	header := func() string {
		t.Helper()
		elements, _, _, _, err := index.SpecSnapshot(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, elem := range elements {
			if elem.Ref == fingerprintFixturePath+":header" {
				return elem.Fingerprint
			}
		}
		t.Fatal("no Go header")
		return ""
	}
	before := header()
	writeSpecFile(t, root, fingerprintFixturePath, broken, stamp, stamp)
	if after := header(); after == before {
		t.Fatalf("syntactically broken Go function call reused valid header %q", before)
	}
}

func TestSpecGoFingerprintVersionRetainsHistoricalConfirmation(t *testing.T) {
	for _, changedSpec := range []bool{false, true} {
		name := "unchanged spec"
		if changedSpec {
			name = "changed spec"
		}
		t.Run(name, func(t *testing.T) {
			const doc = "Docs/guide.md"
			const guide = "# Guide\n\n## Message\nThe return value belongs to `internal/core/example.go:Message`.\n"
			// This is the previous release's SHA-256/64 sum of the folded Message span.
			const legacyPrint = "b93dc319d606e366"
			link := specs.LinkKey{Spec: doc + ":Guide > Message", Code: "internal/core.Message"}
			row := link.Spec + "|" + link.Code
			stamp := time.Now().Add(-time.Hour)
			root := specWorkspace(t, map[string]string{
				"go.mod":               "module example.com/ws\n\ngo 1.26\n",
				fingerprintFixturePath: fingerprintFixtureCode,
				doc:                    guide,
			}, stamp, stamp)
			kernel, err := core.NewRealKernelWithWorkspace(root)
			if err != nil {
				t.Fatal(err)
			}
			scanner := NewScanner()
			var now int64 = 100
			scanner.specMeasure.now = func() int64 { return now }
			scan := func() {
				t.Helper()
				now += 10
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
					t.Fatalf("fixture did not have a production link: %v", old)
				}
				c.CodeFingerprint = legacyPrint
				old[link] = c
				return old, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if changedSpec {
				writeSpecFile(t, root, doc, guide+"This is a new review sentence.\n", stamp, stamp)
			}
			scanner = NewScanner()
			scanner.specMeasure.now = func() int64 { return now }
			scan()

			persisted, err := store.Load()
			if err != nil {
				t.Fatal(err)
			}
			if persisted[link].CodeFingerprint != legacyPrint || !hasRow(factRows(t, kernel, "spec_drift"), row) {
				t.Fatalf("historical confirmation was not retained as drift: %+v, %v", persisted[link], factRows(t, kernel, "spec_drift"))
			}
			confirmer := NewSpecLinkConfirmer(kernel, root)
			if _, err := confirmer.ConfirmSpecLink(link.Spec, link.Code); err != nil {
				t.Fatal(err)
			}
			if hasRow(factRows(t, kernel, "spec_drift"), row) {
				t.Fatal("explicit confirmation left historical drift")
			}
			persisted, err = store.Load()
			if err != nil || persisted[link].CodeFingerprint == "" || persisted[link].CodeFingerprint == legacyPrint {
				t.Fatalf("explicit review did not persist the current fingerprint: %+v, %v", persisted[link], err)
			}
			writeSpecFile(t, root, fingerprintFixturePath, fingerprintEditedCode, stamp, stamp)
			scan()
			if !hasRow(factRows(t, kernel, "spec_drift"), row) {
				t.Fatal("a later literal change reused the confirmed revision")
			}
		})
	}
}
