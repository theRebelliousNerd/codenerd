package observation

import (
	"encoding/json"
	"strings"
	"testing"
)

func rejectedReceipt() EffectReceipt {
	return EffectReceipt{
		Call: "call-7", Tool: "write_file", Seq: 3,
		Effects: []ResourceEffect{
			{Path: "cfg.json", Before: "sha256:aa", After: "sha256:bb", State: "changed"},
			{Path: "other.json", Before: "sha256:cc", After: "sha256:cc", State: "unchanged"},
		},
		Validation: "rejected", Reason: "invalid JSON", Recovery: "/repair",
	}
}

// A parent used to receive the changed path and nothing about the call
// behind it: a write validation rejected projected exactly like one it
// passed. The receipt's recovery now reaches the parent as uncertainty.
func TestProjectReturn_CarriesAnUnsettledEffectReceipt(t *testing.T) {
	r := Return{Output: "done", Outcome: "/unverified", Changed: []string{"cfg.json"}, Effects: []EffectReceipt{rejectedReceipt()}}
	text := ProjectReturn(r, ReturnLimits{}).Text("")
	for _, want := range []string{"tool effect not settled", "write_file (call-7) changed cfg.json", "validation rejected (invalid JSON)", "/repair"} {
		if !strings.Contains(text, want) {
			t.Errorf("projection missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "other.json") {
		t.Errorf("an unchanged resource was reported as changed:\n%s", text)
	}
	if !strings.Contains(r.PartialState(), "owed recovery /repair") {
		t.Errorf("partial state lost the receipt:\n%s", r.PartialState())
	}
}

func TestProjectReturn_AMeasuredReceiptAddsNoUncertainty(t *testing.T) {
	measured := rejectedReceipt()
	measured.Validation, measured.Reason, measured.Recovery = "verified", "", ""
	r := Return{Output: "done", Effects: []EffectReceipt{measured}}
	if got := ProjectReturn(r, ReturnLimits{}).Uncertainty; len(got) != 0 {
		t.Fatalf("a measured change is not uncertainty: %v", got)
	}
}

// Receipts are retained with the return: identities only, round-tripping.
func TestReturn_EffectsSurviveSerialization(t *testing.T) {
	b, err := json.Marshal(Return{Effects: []EffectReceipt{rejectedReceipt()}})
	if err != nil {
		t.Fatal(err)
	}
	var back Return
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if len(back.Effects) != 1 || back.Effects[0].Effects[0].After != "sha256:bb" || back.Effects[0].Recovery != "/repair" {
		t.Fatalf("round trip lost the receipt: %+v", back.Effects)
	}
}

func TestUnsettled_WhenClosureOwed_ShouldNameOnlyCurrentPaths(t *testing.T) {
	r := rejectedReceipt()
	r.Closure = &EffectClosure{State: ClosureOwed, Current: []string{"cfg.json"}, Recovery: "/reconcile"}
	got := r.Unsettled()
	if got == "" {
		t.Fatal("owed closure should stay unsettled")
	}
	if !strings.Contains(got, "cfg.json") {
		t.Fatalf("owed closure should name current path, got %q", got)
	}
	if !strings.Contains(got, "/reconcile") {
		t.Fatalf("owed closure should use closure recovery, got %q", got)
	}
}

func TestUnsettled_WhenClosureUnknown_ShouldSaySoDistinctly(t *testing.T) {
	r := rejectedReceipt()
	r.Closure = &EffectClosure{State: ClosureUnknown}
	got := r.Unsettled()
	if !strings.Contains(got, "could not be read") {
		t.Fatalf("unknown closure must be explicit, got %q", got)
	}
	if !strings.Contains(got, "/repair") {
		t.Fatalf("unknown closure should keep call-time recovery, got %q", got)
	}
}

func TestUnsettled_WhenClosureSettled_ShouldAddNothing(t *testing.T) {
	r := rejectedReceipt()
	r.Closure = &EffectClosure{State: ClosureSettled}
	if got := r.Unsettled(); got != "" {
		t.Fatalf("settled closure should be measured, got %q", got)
	}
}

func TestUnsettled_WhenClosureSuperseded_ShouldAddNothing(t *testing.T) {
	r := rejectedReceipt()
	r.Closure = &EffectClosure{State: ClosureSuperseded}
	if got := r.Unsettled(); got != "" {
		t.Fatalf("superseded closure should be measured, got %q", got)
	}
}

func TestUnsettled_WhenHandlerFailed_ShouldNameHandlerFailure(t *testing.T) {
	r := rejectedReceipt()
	r.HandlerError = "exit status 1"
	got := r.Unsettled()
	if !strings.Contains(got, "handler failed: exit status 1") {
		t.Fatalf("handler failure should be named, got %q", got)
	}
}

func TestUnsettled_WhenReasonBlank_ShouldFallBackToValidation(t *testing.T) {
	r := rejectedReceipt()
	r.Reason = "   "
	got := r.Unsettled()
	if !strings.Contains(got, "validation rejected (rejected)") {
		t.Fatalf("blank reason should fall back to validation, got %q", got)
	}
}

func TestEffectProjectionDistinguishesUnreadablePathsAndClosure(t *testing.T) {
	e := rejectedReceipt()
	e.Effects = append(e.Effects, ResourceEffect{Path: "pending.json", State: "unknown"})
	e.Closure = &EffectClosure{State: ClosureOwed, Recovery: "/reconcile", Current: []string{"pending.json"}}
	assertUnknown := func(t *testing.T, needle string) {
		t.Helper()
		r := Return{Output: "checked files", Effects: []EffectReceipt{e}}
		for _, text := range []string{ProjectReturn(r, ReturnLimits{}).Text(""), r.PartialState()} {
			if !strings.Contains(text, "pending.json") || !strings.Contains(text, needle) || strings.Contains(text, "changed pending.json") {
				t.Errorf("unreadable path was reported incorrectly: %s", text)
			}
		}
	}
	assertUnknown(t, "unknown")
	if strings.Contains(e.Unsettled(), "cfg.json") {
		t.Errorf("superseded path still listed: %s", e.Unsettled())
	}
	for _, state := range []string{ClosureUnknown, "", "future_state"} {
		t.Run("closure_"+state, func(t *testing.T) {
			e.Closure = &EffectClosure{State: state}
			assertUnknown(t, "could not be read")
			if !strings.Contains(e.Unsettled(), "changed cfg.json") {
				t.Errorf("lost observed change: %s", e.Unsettled())
			}
		})
	}
	t.Run("unreadable without a recovery", func(t *testing.T) {
		e.Closure = nil
		e.Recovery = ""
		assertUnknown(t, "unknown")
	})
}
