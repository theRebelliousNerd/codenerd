package session

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"codenerd/internal/perception"
	"codenerd/internal/store"
	"codenerd/internal/tools"
	"codenerd/internal/types"
)

func personaStore(t *testing.T) *store.LearningStore {
	t.Helper()
	ls, err := store.NewLearningStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ls.Close() })
	return ls
}

func learnedPredicates(t *testing.T, ls *store.LearningStore, persona string) map[string]string {
	t.Helper()
	rows, err := ls.Load(persona)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, r := range rows {
		parts := make([]string, 0, len(r.FactArgs))
		for _, a := range r.FactArgs {
			parts = append(parts, types.ExtractString(a))
		}
		out[r.FactPredicate] = strings.Join(parts, " | ")
	}
	return out
}

// The coder, tester, reviewer and researcher stores held zero learnings: the
// personas run as session-executor turns, and nothing on that path wrote
// their stores, though their profiles enable learning. A turn's settlement
// now records what it taught into its own persona's store: here a write a
// validator rejected and a later write repaired.
func TestPersonaLearning_ACorrectedTurnTeachesItsPersona(t *testing.T) {
	if p := personaForVerb("/fix"); p != "coder" {
		t.Fatalf("/fix runs as %q, want coder", p)
	}
	k := realKernel(t)
	gate := &scriptedGate{answers: []types.ToolValidation{
		{State: types.ToolValidationRejected, Reason: "invalid JSON"},
		{State: types.ToolValidationVerified},
	}}
	e, cfg, _ := effectFixture(t, k, gate, nil)
	ls := personaStore(t)
	e.SetShardLearnings(ls)
	e.SetLearningPolicy(func(persona string) bool { return persona == "coder" })

	result := &ExecutionResult{Intent: perception.Intent{Verb: "/fix", Category: "/mutation"}}
	e.executeToolBatch(context.Background(), []types.ToolCall{writeCall("c1", "a.json", `{"a":`)}, cfg, result)
	e.executeToolBatch(context.Background(), []types.ToolCall{writeCall("c2", "a.json", `{"a":1}`)}, cfg, result)
	_ = e.checkHollowSuccess(result)
	e.persistTurn(context.Background(), "fix the config file", result.Intent, result, turnTelemetry{})

	got := learnedPredicates(t, ls, "coder")
	if c := got["correction_pattern"]; !strings.Contains(c, "a.json") || !strings.Contains(c, "invalid JSON") {
		t.Fatalf("the coder learned no correction from the repaired write: %v", got)
	}
}

// A failed turn teaches its persona why it failed; a persona whose profile
// disables learning records nothing, and its turns are not handed to the
// prompt-evolution recorder either (the same enable_learning gate).
func TestPersonaLearning_TheProfileGateIsHonoured(t *testing.T) {
	e := NewExecutor(nil, nil, nil, nil, nil, nil)
	ls := personaStore(t)
	e.SetShardLearnings(ls)
	sink := &recordingSink{}
	e.SetTurnRecorder(sink)
	e.SetLearningPolicy(func(persona string) bool { return persona != "reviewer" })

	failed := &ExecutionResult{TurnOutcome: "/hollow", MissingEvidence: []string{"/test_run"}, Error: errors.New("hollow success")}
	e.persistTurn(context.Background(), "add a retry test", perception.Intent{Verb: "/test"}, failed, turnTelemetry{})
	if f := learnedPredicates(t, ls, personaForVerb("/test"))["failure_pattern"]; !strings.Contains(f, "missing evidence /test_run") {
		t.Fatalf("the failed turn taught its persona nothing: %q", f)
	}

	review := &ExecutionResult{TurnOutcome: "/failed", Error: errors.New("review crashed")}
	before := len(sink.all())
	e.persistTurn(context.Background(), "review auth", perception.Intent{Verb: "/review"}, review, turnTelemetry{})
	if got := learnedPredicates(t, ls, "reviewer"); len(got) != 0 {
		t.Fatalf("a persona with learning disabled recorded %v", got)
	}
	if len(sink.all()) != before {
		t.Fatal("a persona with learning disabled was handed to the turn recorder")
	}
}

func TestPersonaLearning_RepairRequiresObservedCurrentTransition(t *testing.T) {
	for _, mode := range []string{"observed", "external", "external_before_verified", "external_after_verified", "external_after_closure", "intervening", "unreadable", "other_path", "same_bytes", "unvalidated", "handler_failed"} {
		t.Run(mode, func(t *testing.T) {
			state := types.ToolValidationVerified
			if mode == "unvalidated" {
				state = types.ToolValidationIncomplete
			}
			gate := &scriptedGate{answers: []types.ToolValidation{
				{State: types.ToolValidationRejected, Reason: "invalid JSON"},
				{State: state},
			}}
			e, cfg, dir := effectFixture(t, realKernel(t), gate, nil)
			ls := personaStore(t)
			e.SetShardLearnings(ls)
			result := &ExecutionResult{Intent: perception.Intent{Verb: "/fix", Category: "/mutation"}}
			run := func(id, name, value string) {
				e.executeToolBatch(context.Background(), []types.ToolCall{writeCall(id, name, value)}, cfg, result)
			}
			replace := func(value string) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(dir, "a.json"), []byte(value), 0644); err != nil {
					t.Fatal(err)
				}
			}
			run("rejected", "a.json", "broken")
			switch mode {
			case "observed", "unvalidated", "external_after_closure":
				run("later", "a.json", "repaired")
			case "external":
				replace("by someone else")
			case "handler_failed":
				registerTestTool(t, &tools.Tool{
					Name: "fs_write", Effect: tools.EffectWrite, Category: tools.CategoryGeneral,
					Execute: func(_ context.Context, _ map[string]any) (string, error) {
						replace("repaired")
						return "", errors.New("index update failed")
					},
				})
				run("later", "a.json", "repaired")
				if len(result.ToolReceipts) != 2 || result.ToolReceipts[1].HandlerError == "" ||
					result.ToolReceipts[1].Validation.State != types.ToolValidationVerified {
					t.Fatalf("missing handler failure with verified revalidation: %+v", result.ToolReceipts)
				}
			case "external_before_verified":
				replace("by someone else")
				run("later", "a.json", "repaired")
			case "intervening":
				run("interim", "a.json", "intermediate bytes")
				replace("broken")
				run("later", "a.json", "repaired")
			case "external_after_verified":
				run("later", "a.json", "repaired")
				replace("by someone else")
			case "unreadable":
				run("later", "a.json", "repaired")
				path := filepath.Join(dir, "a.json")
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(path, 0755); err != nil {
					t.Fatal(err)
				}
			case "other_path":
				replace("by someone else")
				run("later", "b.json", "different resource")
			case "same_bytes":
				run("later", "a.json", "broken")
				replace("by someone else")
			}
			turn := result.turnAtom()
			e.assertSupersededEffects(turn, result)
			e.recordEffectClosure(turn, result)
			if c := result.ToolReceipts[0].Closure; c == nil || c.State != "superseded" {
				t.Fatalf("rejected closure: %+v", c)
			}
			if mode == "external_after_closure" {
				replace("changed after closure")
			}
			result.TurnOutcome = "/done"
			e.persistTurn(context.Background(), "fix the config file", result.Intent, result, turnTelemetry{})
			got := learnedPredicates(t, ls, "coder")
			if mode == "observed" {
				if !strings.Contains(got["correction_pattern"], "invalid JSON") || got["success_pattern"] == "" {
					t.Fatalf("missing durable correction or success: %v", got)
				}
			} else if len(got) != 0 {
				t.Fatalf("unproven repair became durable learning: %v", got)
			}
		})
	}
}

func TestPersonaLearning_PartialRepairNamesOnlyProvenPaths(t *testing.T) {
	for _, mode := range []string{"partial", "partial_external", "unknown", "all"} {
		t.Run(mode, func(t *testing.T) {
			gate := &scriptedGate{answers: []types.ToolValidation{
				{State: types.ToolValidationRejected, Reason: "invalid JSON"},
				{State: types.ToolValidationVerified},
			}}
			e, cfg, dir := effectFixture(t, realKernel(t), gate, nil)
			ls := personaStore(t)
			e.SetShardLearnings(ls)
			singleWrite := tools.Global().Get("fs_write").Execute
			registerTestTool(t, &tools.Tool{
				Name:     "fs_write",
				Effect:   tools.EffectWrite,
				Category: tools.CategoryGeneral,
				Execute: func(ctx context.Context, args map[string]any) (string, error) {
					paths, multiple := args["paths"].([]string)
					if !multiple {
						return singleWrite(ctx, args)
					}
					for _, path := range paths {
						if mode == "unknown" && path == "b.json" {
							continue
						}
						if err := os.WriteFile(filepath.Join(dir, path), []byte("broken"), 0644); err != nil {
							return "", err
						}
					}
					return "wrote configuration", nil
				},
			})
			if mode == "unknown" {
				if err := os.Mkdir(filepath.Join(dir, "b.json"), 0755); err != nil {
					t.Fatal(err)
				}
			}
			result := &ExecutionResult{Intent: perception.Intent{Verb: "/fix", Category: "/mutation"}}
			e.executeToolBatch(context.Background(), []types.ToolCall{{
				ID: "rejected", Name: "fs_write", Input: map[string]any{"paths": []string{"a.json", "b.json"}},
			}}, cfg, result)
			if len(result.ToolReceipts) != 1 || len(result.ToolReceipts[0].Effects) != 2 || result.ToolReceipts[0].Validation.State != types.ToolValidationRejected {
				t.Fatalf("missing two-path rejection: %+v", result.ToolReceipts)
			}
			if mode == "all" {
				e.executeToolBatch(context.Background(), []types.ToolCall{writeCall("repair-b", "b.json", "fixed b")}, cfg, result)
			}
			e.executeToolBatch(context.Background(), []types.ToolCall{writeCall("repair-a", "a.json", "fixed a")}, cfg, result)
			if mode == "partial_external" {
				if err := os.WriteFile(filepath.Join(dir, "b.json"), []byte("changed independently"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			turn := result.turnAtom()
			e.assertSupersededEffects(turn, result)
			e.recordEffectClosure(turn, result)
			result.TurnOutcome = "/done"
			hollow := mode == "partial" || mode == "unknown"
			if hollow {
				result.TurnOutcome = "/hollow"
			}
			e.persistTurn(context.Background(), "fix both configs", result.Intent, result, turnTelemetry{})
			got := learnedPredicates(t, ls, "coder")
			correction := got["correction_pattern"]
			if !strings.Contains(correction, "a.json") || strings.Contains(correction, "b.json") != (mode == "all") {
				t.Fatalf("wrong paths credited: %v", got)
			}
			if (got["success_pattern"] != "") != (mode == "all") || (got["failure_pattern"] != "") != hollow {
				t.Fatalf("wrong outcome learning: %v", got)
			}
		})
	}
}
