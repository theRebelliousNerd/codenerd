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

type compiledLiteralFixture struct {
	name, file, source, legacy, language string
}

var compiledLiteralExpansionFixtures = []compiledLiteralFixture{
	{"Kotlin", "src/Message.kt", "fun message(): String = \"\"\"two  spaces\"\"\"\nfun main() { print(message()) }\n", "a3a64a955784651b", codemodel.LangKotlin},
	{"Swift", "src/message.swift", "func message() -> String { #\"two  spaces\"# }\nprint(message(), terminator: \"\")\n", "8d03a23459024503", codemodel.LangSwift},
	{"Ruby", "src/message.rb", "def message\n  'two  spaces'\nend\nprint message\n", "6bcd4f2c91c3b861", codemodel.LangRuby},
	{"PHP", "src/message.php", "<?php\nfunction message(): string {\n    return 'two  spaces';\n}\necho message();\n", "cee2dc0699671af8", codemodel.LangPHP},
}

func TestStructureIndexSpecSnapshotCompiledLiteralWhitespace(t *testing.T) {
	fixtures := []compiledLiteralFixture{
		{name: "Rust string", file: "src/module.rs", source: "pub fn message() -> &'static str { \"two  spaces\" }\n"},
		{name: "Rust raw", file: "src/module.rs", source: "pub fn message() -> &'static str { r#\"first\ntwo  spaces\"# }\n"},
		{name: "C string", file: "src/module.c", source: compiledFingerprintCSource},
		{name: "C++ raw", file: "src/module.cpp", source: "const char* message() { return R\"TEXT(first\ntwo  spaces)TEXT\"; }\n"},
		{name: "CSharp verbatim", file: "src/module.cs", source: "public class Sample { public static string message() { return @\"first\ntwo  spaces\"; } }\n"},
		{name: "Java text block", file: "src/Sample.java", source: "public class Sample { public static String message() { return \"\"\"\n    first\n    two  spaces\n    \"\"\"; } }\n"},
	}
	for _, fixture := range append(fixtures, compiledLiteralExpansionFixtures...) {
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
	c := compiledLiteralFixture{"C", "src/module.c", compiledFingerprintCSource, "98c905997698b844", codemodel.LangC}
	type migrationCase struct {
		compiledLiteralFixture
		changedSpec bool
	}
	cases := []migrationCase{{c, false}, {c, true}}
	for _, fixture := range compiledLiteralExpansionFixtures {
		cases = append(cases, migrationCase{fixture, false})
	}
	for _, fixture := range cases {
		name := "unchanged spec"
		if fixture.changedSpec {
			name = "changed spec"
		}
		if fixture.language != codemodel.LangC {
			name = fixture.name + "/" + name
		}
		t.Run(name, func(t *testing.T) {
			codeFile, legacyPrint := fixture.file, fixture.legacy
			const doc = "Docs/guide.md"
			guide := "# Guide\n\n## Message\n"
			if fixture.language == codemodel.LangC {
				guide += "The return value of `" + codeFile + ":message`.\n"
			} else {
				guide += "<!-- implements: " + codeFile + ":message -->\nDescribe the message.\n"
			}
			link := specs.LinkKey{Spec: doc + ":Guide > Message", Code: codeFile + ":message"}
			row := link.Spec + "|" + link.Code
			stamp := time.Now().Add(-time.Hour)
			root := specWorkspace(t, map[string]string{codeFile: fixture.source, doc: guide}, stamp, stamp)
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
			if fixture.changedSpec {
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
			if err != nil || !strings.HasPrefix(persisted[link].CodeFingerprint, codemodel.CompiledFingerprintV1Prefix+fixture.language+":") ||
				hasRow(factRows(t, kernel, "spec_drift"), row) {
				t.Fatalf("explicit review did not persist new native source evidence: %+v, %v", persisted[link], err)
			}
			edited := strings.Replace(fixture.source, "two  spaces", "two spaces", 1)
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
