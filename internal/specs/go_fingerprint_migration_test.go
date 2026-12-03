package specs

import "testing"

func TestReconcileRequiresReviewForNewGoFingerprintVersion(t *testing.T) {
	link := Link{SpecRef: "guide:Message", CodeRef: "example.Message"}
	key := LinkKey{Spec: link.SpecRef, Code: link.CodeRef}
	for _, test := range []struct {
		name, oldCode, newSpec, newCode string
		keep                            bool
	}{
		{"migration with same spec", "b93dc319d606e366", "old", "go1:2f3a", true},
		{"migration with changed spec", "b93dc319d606e366", "new", "go1:2f3a", true},
		{"comparable two sided edits", "go1:df88", "new", "go1:2f3a", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			old := Confirmations{key: {SpecFingerprint: "old", CodeFingerprint: test.oldCode, ConfirmedAt: 5}}
			result := Reconcile(old, []Link{link}, map[string]string{link.SpecRef: test.newSpec}, map[string]string{link.CodeRef: test.newCode}, 12)
			if entry := result[key]; (entry.ConfirmedAt == 5) != test.keep || (entry.CodeFingerprint == test.oldCode) != test.keep {
				t.Fatalf("wrong confirmation for changed fingerprint family: %+v", entry)
			}
		})
	}
}
