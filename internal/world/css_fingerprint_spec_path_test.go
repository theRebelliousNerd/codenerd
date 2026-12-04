package world

import (
	"context"
	"testing"
	"time"

	"codenerd/internal/core"
	"codenerd/internal/specs"
	"codenerd/internal/world/codemodel"
)

func TestStructureIndexCSSDistinguishesSelectorWhitespace(t *testing.T) {
	const path = "src/card.module.css"
	const compound = ".a.b { color: red; }"
	const descendant = ".a .b { color: red; }"
	const stampStart = "@media screen {\r\n  "
	const stampEnd = "\r\n}\r\n"
	stamp := time.Now().Add(-time.Hour)
	root := specWorkspace(t, map[string]string{path: stampStart + compound + stampEnd}, stamp, stamp)
	index := NewStructureIndex(root)
	snapshot := func() map[string]string {
		t.Helper()
		elements, _, _, _, err := index.SpecSnapshot(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		fingerprints := make(map[string]string, len(elements))
		for _, element := range elements {
			if element.File == path {
				fingerprints[element.Ref] = element.Fingerprint
			}
		}
		return fingerprints
	}
	before := snapshot()
	writeSpecFile(t, root, path, stampStart+descendant+stampEnd, stamp, stamp)
	after := snapshot()

	for _, pair := range [][2]string{
		{path + ":header", path + ":header"},
		{path + ":rule/%40media+screen", path + ":rule/%40media+screen"},
		{path + ":rule/%40media+screen/.a.b", path + ":rule/%40media+screen/.a+.b"},
	} {
		if before[pair[0]] == "" || after[pair[1]] == "" || before[pair[0]] == after[pair[1]] {
			t.Errorf("CSS selector spacing lost for %v, snapshots %v and %v", pair, before, after)
		}
	}
	if want := codemodel.Fingerprint(codemodel.LangCSS, stampStart+descendant+stampEnd); after[path+":header"] != want {
		t.Fatalf("CSS file did not retain exact observed bytes: %v, want %s", after, want)
	}
	if want := codemodel.Fingerprint(codemodel.LangCSS, descendant); after[path+":rule/%40media+screen/.a+.b"] != want {
		t.Fatalf("CSS rule was not fingerprinted at its exact range: %v, want %s", after, want)
	}
}

func TestCSSRuleSpecAnnotationReachesStore(t *testing.T) {
	const file = "src/card.module.css"
	const doc = "Docs/guide.md"
	const rule = ".card { color: red; }"
	ref := file + ":rule/.card"
	stamp := time.Now().Add(-time.Hour)
	root := specWorkspace(t, map[string]string{
		file: rule + "\n",
		doc:  "# Card style\n<!-- implements: " + ref + " -->\n",
	}, stamp, stamp)
	kernel, err := core.NewRealKernelWithWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}
	result, err := NewScanner().Refresh(context.Background(), root, nil, kernel, IncrementalOptions{})
	if err != nil || result == nil || !result.SpecMeasured {
		t.Fatalf("CSS spec refresh: %+v, %v", result, err)
	}
	confirmations, err := specs.OpenStore(root).Load()
	if err != nil {
		t.Fatal(err)
	}
	link := specs.LinkKey{Spec: doc + ":Card style", Code: ref}
	if got, want := confirmations[link].CodeFingerprint, codemodel.Fingerprint(codemodel.LangCSS, rule); got != want {
		t.Fatalf("CSS rule annotation confirmation fingerprint %q, want %q (links %v)", got, want, confirmations.Keys())
	}
}
