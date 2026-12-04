package world

import (
	"testing"
	"time"

	"codenerd/internal/core"
	"codenerd/internal/specs"
	"codenerd/internal/tools"
	"codenerd/internal/tools/codedom"
	"codenerd/internal/world/codemodel"
)

func TestStructureIndexSpecSnapshotSQLRawFingerprint(t *testing.T) {
	const path = "migrations/schema.SQL"
	const declaration = "CREATE VIEW \"two  spaces\" AS SELECT 'first\r\nsecond' AS value;"
	const initial = "-- authored line\r\n" + declaration + "\r\n"
	const ref = path + `:"two  spaces"`
	stamp := time.Now().Add(-time.Hour)
	root := specWorkspace(t, map[string]string{path: initial}, stamp, stamp)
	index := NewStructureIndex(root)
	snapshot := func() [2]string {
		t.Helper()
		elements, _, _, _, err := index.SpecSnapshot(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		var prints [2]string
		for _, element := range elements {
			switch element.Ref {
			case path + ":header":
				prints[0] = element.Fingerprint
			case ref:
				prints[1] = element.Fingerprint
			}
		}
		if prints[0] == "" || prints[1] == "" {
			t.Fatalf("missing SQL scope: %+v", elements)
		}
		return prints
	}
	before := snapshot()
	if want := [2]string{codemodel.Fingerprint(codemodel.LangSQL, initial), codemodel.Fingerprint(codemodel.LangSQL, declaration)}; want != before {
		t.Fatalf("world fingerprints %v, want %v", before, want)
	}
	layout := "-- authored line\nCREATE\nVIEW \"two  spaces\" AS SELECT    'first\r\nsecond' AS value ;\n"
	writeSpecFile(t, root, path, layout, stamp, stamp)
	if got := snapshot(); got != before {
		t.Fatalf("external layout changed world fingerprints: %v / %v", before, got)
	}
	edited := "-- authored line\r\nCREATE VIEW \"two  spaces\" AS SELECT 'first\rsecond' AS value;\r\n"
	writeSpecFile(t, root, path, edited, stamp, stamp)
	if got := snapshot(); got[0] == before[0] || got[1] == before[1] {
		t.Fatalf("literal CRLF to CR shared world fingerprints: %v / %v", before, got)
	}
}

func TestSQLRegisteredSpecConfirmationTracksLiteralEdits(t *testing.T) {
	const path = "db/schema.sql"
	const guide = "Docs/guide.md"
	const source = "CREATE VIEW item AS SELECT 'a  b' AS value;"
	const doc = "# Guide\n\n## Item\n<!-- implements: db/schema.sql:item -->\nRead the item label.\n"
	key := specs.LinkKey{Spec: guide + ":Guide > Item", Code: path + ":item"}
	row := key.Spec + "|" + key.Code
	stamp := time.Now().Add(-time.Hour)
	root := specWorkspace(t, map[string]string{path: source, guide: doc}, stamp, stamp)
	ctx := tools.WithWorkspaceRoot(t.Context(), root)
	kernel, err := core.NewRealKernelWithWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}
	scanner := NewScanner()
	now := int64(100)
	scan := func() {
		t.Helper()
		now += 10
		scanner.specMeasure.now = func() int64 { return now }
		result, err := scanner.Refresh(ctx, root, nil, kernel, IncrementalOptions{})
		if err != nil || result == nil || !result.SpecMeasured {
			t.Fatalf("spec refresh: %v, %v", result, err)
		}
	}
	scan()
	store := specs.OpenStore(root)
	// Seed the retained legacy whitespace digest from before SQL versioning.
	const legacy = "8693123f403e8946"
	if _, err := store.Update(func(old specs.Confirmations) (specs.Confirmations, error) {
		confirmation, ok := old[key]
		if !ok {
			t.Fatalf("missing SQL spec link: %v", old)
		}
		confirmation.CodeFingerprint = legacy
		old[key] = confirmation
		return old, nil
	}); err != nil {
		t.Fatal(err)
	}
	// Moving both sides must not reconcile incomparable digest formats.
	writeSpecFile(t, root, guide, doc+"A reviewed label.\n", stamp, stamp)
	scanner = NewScanner()
	scan()
	historical, err := store.Load()
	if err != nil || historical[key].CodeFingerprint != legacy || historical[key].SpecChangedAt == 0 || historical[key].CodeChangedAt == 0 {
		t.Fatalf("legacy SQL confirmation escaped review: %+v, %v", historical[key], err)
	}

	registry := tools.NewRegistry()
	if err := codedom.RegisterAll(registry); err != nil {
		t.Fatal(err)
	}
	confirmer := NewSpecLinkConfirmer(kernel, root)
	now += 10
	confirmer.now = func() int64 { return now }
	codedom.RegisterSpecLinkConfirmer(confirmer)
	t.Cleanup(func() { codedom.RegisterSpecLinkConfirmer(nil) })
	if _, err := registry.Execute(ctx, "confirm_spec_link", map[string]any{"spec_ref": key.Spec, "code_ref": key.Code}); err != nil {
		t.Fatal(err)
	}
	persisted, err := store.Load()
	if err != nil || persisted[key].CodeFingerprint != codemodel.Fingerprint(codemodel.LangSQL, source) {
		t.Fatalf("registered SQL confirmation did not persist current evidence: %+v, %v", persisted[key], err)
	}

	writeSpecFile(t, root, path, "CREATE VIEW item\r\nAS SELECT  'a  b' AS value ;", stamp, stamp)
	scan()
	if hasRow(factRows(t, kernel, "spec_drift"), row) {
		t.Fatal("layout-only edit caused SQL spec drift")
	}
	writeSpecFile(t, root, path, "CREATE VIEW item\r\nAS SELECT  'a b' AS value ;", stamp, stamp)
	scan()
	if !hasRow(factRows(t, kernel, "spec_drift"), row) {
		t.Fatal("SQL literal whitespace reused confirmed evidence")
	}
}
