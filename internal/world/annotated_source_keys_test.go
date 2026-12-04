package world

import (
	"strings"
	"testing"
	"time"

	"codenerd/internal/core"
	"codenerd/internal/specs"
	"codenerd/internal/world/codemodel"
)

func TestAnnotationPreservesAuthoredHashAndOrdinal(t *testing.T) {
	const doc = "Docs/ui.md"
	files := map[string]string{
		"web/page.html": "<main id=hero>Hi</main>",
		"web/card.css":  ".card { color: red; }\n.card { color: gold; }",
	}
	cases := []struct{ section, ref, lang, text string }{
		{"Hero", "web/page.html:main#hero", codemodel.LangHTML, files["web/page.html"]},
		{"Card", "web/card.css:rule/.card#2", codemodel.LangCSS, ".card { color: gold; }"},
	}
	var guide strings.Builder
	for _, c := range cases {
		guide.WriteString("# " + c.section + "\n<!-- implements: " + c.ref + " -->\n\n")
	}
	files[doc] = guide.String()
	stamp := time.Now().Add(-time.Hour)
	root := specWorkspace(t, files, stamp, stamp)
	kernel, err := core.NewRealKernelWithWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}
	res, err := NewScanner().Refresh(t.Context(), root, nil, kernel, IncrementalOptions{})
	if err != nil || res == nil || !res.SpecMeasured {
		t.Fatalf("refresh: %+v, %v", res, err)
	}
	links, err := specs.OpenStore(root).Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		key := specs.LinkKey{Spec: doc + ":" + c.section, Code: c.ref}
		if got, want := links[key].CodeFingerprint, codemodel.Fingerprint(c.lang, c.text); got != want {
			t.Errorf("stored %s fingerprint %q, want %q; links %v", c.ref, got, want, links.Keys())
		}
	}
}
