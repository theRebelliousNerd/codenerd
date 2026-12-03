package world

import (
	"context"
	"strings"
	"testing"
	"time"

	"codenerd/internal/core"
	"codenerd/internal/specs"
	"codenerd/internal/world/codemodel"
)

const compiledFingerprintCSource = "const char* message(void) { return \"two  spaces\"; }\n"

func TestStructureIndexSpecSnapshotCompiledLiteralWhitespace(t *testing.T) {
	for _, fixture := range []struct{ name, file, source string }{
		{"Rust string", "src/module.rs", "pub fn message() -> &'static str { \"two  spaces\" }\n"},
		{"Rust raw", "src/module.rs", "pub fn message() -> &'static str { r#\"first\ntwo  spaces\"# }\n"},
		{"C string", "src/module.c", compiledFingerprintCSource},
		{"C++ raw", "src/module.cpp", "const char* message() { return R\"TEXT(first\ntwo  spaces)TEXT\"; }\n"},
		{"CSharp verbatim", "src/module.cs", "public class Sample { public static string message() { return @\"first\ntwo  spaces\"; } }\n"},
		{"Java text block", "src/Sample.java", "public class Sample { public static String message() { return \"\"\"\n    first\n    two  spaces\n    \"\"\"; } }\n"},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			stamp := time.Now().Add(-time.Hour)
			root := specWorkspace(t, map[string]string{fixture.file: fixture.source}, stamp, stamp)
			index := NewStructureIndex(root)
			snapshot := func() (specs.Element, specs.Element) {
				t.Helper()
				elements, _, _, _, err := index.SpecSnapshot(context.Background(), nil)
				if err != nil {
					t.Fatal(err)
				}
				var declaration, header specs.Element
				for _, element := range elements {
					if element.File != fixture.file {
						continue
					}
					if element.Name == "message" {
						declaration = element
					}
					if element.Ref == fixture.file+":header" {
						header = element
					}
				}
				if declaration.Ref == "" || header.Ref == "" {
					t.Fatalf("missing declaration or file address: %+v", elements)
				}
				return declaration, header
			}
			before, beforeHeader := snapshot()
			edited := strings.Replace(fixture.source, "two  spaces", "two spaces", 1)
			writeSpecFile(t, root, fixture.file, edited, stamp, stamp)
			after, afterHeader := snapshot()
			if before.Ref != after.Ref || beforeHeader.Ref != afterHeader.Ref {
				t.Fatalf("literal edit changed addresses: %s / %s", before.Ref, after.Ref)
			}
			for _, pair := range [][2]specs.Element{{before, after}, {beforeHeader, afterHeader}} {
				if pair[0].Fingerprint == "" || pair[1].Fingerprint == "" || pair[0].Fingerprint == pair[1].Fingerprint {
					t.Errorf("literal edit shared public %s fingerprint: %q → %q", pair[0].Ref, pair[0].Fingerprint, pair[1].Fingerprint)
				}
			}
		})
	}
}

func TestStructureIndexCompiledRawRangesAndPreprocessorLayout(t *testing.T) {
	const sourcePath = "src/raw.cpp"
	const before = "int unrelated;\r\n\r\n"
	const declaration = "const char* message() {\r\n return R\"TXT(alpha\rbeta\r\ngamma)TXT\";\r\n}"
	const after = "\r\nint other;\r\n"
	stamp := time.Now().Add(-time.Hour)
	source := before + declaration + after
	root := specWorkspace(t, map[string]string{sourcePath: source}, stamp, stamp)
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
	const ref = sourcePath + ":message"
	wantDecl := codemodel.Fingerprint(codemodel.LangCPP, declaration)
	wantFile := codemodel.Fingerprint(codemodel.LangCPP, source)
	if got := snapshot(); got[ref] != wantDecl || got[sourcePath+":header"] != wantFile {
		t.Fatalf("raw mixed-line-ending ranges did not match observed bytes: %v; want %s, %s", got, wantDecl, wantFile)
	}
	writeSpecFile(t, root, sourcePath, strings.Replace(source, "alpha\rbeta", "alpha\nbeta", 1), stamp, stamp)
	if got := snapshot(); got[ref] == wantDecl || got[sourcePath+":header"] == wantFile {
		t.Fatalf("raw literal line delimiter edit shared a fingerprint: %v", got)
	}

	const macroFile = "src/macro.c"
	const functionMacro = "#define M(x) x\n"
	const objectMacro = "#define M (x) x\n"
	writeSpecFile(t, root, macroFile, functionMacro, stamp, stamp)
	function := snapshot()[macroFile+":header"]
	writeSpecFile(t, root, macroFile, objectMacro, stamp, stamp)
	if object := snapshot()[macroFile+":header"]; function == "" || object == "" || function == object {
		t.Fatalf("preprocessor-significant spacing shared a file fingerprint: %q / %q", function, object)
	}
}

func TestSpecCompiledFingerprintVersionRetainsHistoricalConfirmation(t *testing.T) {
	for _, changedSpec := range []bool{false, true} {
		name := "unchanged spec"
		if changedSpec {
			name = "changed spec"
		}
		t.Run(name, func(t *testing.T) {
			const codeFile = "src/module.c"
			const doc = "Docs/guide.md"
			const guide = "# Guide\n\n## Message\nThe return value of `src/module.c:message`.\n"
			const legacyPrint = "98c905997698b844"
			link := specs.LinkKey{Spec: doc + ":Guide > Message", Code: codeFile + ":message"}
			row := link.Spec + "|" + link.Code
			stamp := time.Now().Add(-time.Hour)
			root := specWorkspace(t, map[string]string{codeFile: compiledFingerprintCSource, doc: guide}, stamp, stamp)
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
				result, err := scanner.Refresh(context.Background(), root, nil, kernel, IncrementalOptions{})
				if err != nil || result == nil || !result.SpecMeasured {
					t.Fatalf("spec scan: %v, %v", result, err)
				}
			}
			scan()
			store := specs.OpenStore(root)
			_, err = store.Update(func(old specs.Confirmations) (specs.Confirmations, error) {
				c, ok := old[link]
				if !ok {
					t.Fatalf("missing ordinary native link: %v", old)
				}
				c.CodeFingerprint = legacyPrint
				old[link] = c
				return old, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if changedSpec {
				writeSpecFile(t, root, doc, guide+"Independent documentation change.\n", stamp, stamp)
			}
			scanner = NewScanner()
			scan()
			persisted, err := store.Load()
			if err != nil || persisted[link].CodeFingerprint != legacyPrint || !hasRow(factRows(t, kernel, "spec_drift"), row) {
				t.Fatalf("historical native confirmation escaped review: %+v, %v", persisted[link], err)
			}
			if _, err := NewSpecLinkConfirmer(kernel, root).ConfirmSpecLink(link.Spec, link.Code); err != nil {
				t.Fatal(err)
			}
			persisted, err = store.Load()
			if err != nil || persisted[link].CodeFingerprint == "" || persisted[link].CodeFingerprint == legacyPrint ||
				hasRow(factRows(t, kernel, "spec_drift"), row) {
				t.Fatalf("explicit review did not persist new native source evidence: %+v, %v", persisted[link], err)
			}
			edited := strings.Replace(compiledFingerprintCSource, "two  spaces", "two spaces", 1)
			writeSpecFile(t, root, codeFile, edited, stamp, stamp)
			scan()
			if !hasRow(factRows(t, kernel, "spec_drift"), row) {
				t.Fatal("later native literal change reused confirmed fingerprint")
			}
			writeSpecFile(t, root, doc, guide+"Another paired edit.\n", stamp, stamp)
			scan()
			if hasRow(factRows(t, kernel, "spec_drift"), row) {
				t.Fatal("same-version two-sided changes did not reconcile")
			}
		})
	}
}
