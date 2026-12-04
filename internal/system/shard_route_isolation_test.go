package system

import (
	"context"
	"reflect"
	"slices"
	"testing"

	coreshards "codenerd/internal/core/shards"
	"codenerd/internal/types"
)

func TestShardToolDiscoveryLeavesCortexContextUntouched(t *testing.T) {
	kernel, err := NewDomainCortex(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := kernel.Retract("current_time"); err != nil {
		t.Fatal(err)
	}
	facts := []types.Fact{
		{Predicate: "current_time", Args: []any{int64(123456)}},
		{Predicate: "current_intent", Args: []any{types.MangleAtom("/separate_turn")}},
		{Predicate: "current_shard_type", Args: []any{types.MangleAtom("/reviewer")}},
		{Predicate: "user_intent", Args: []any{types.MangleAtom("/separate_turn"), types.MangleAtom("/query"), types.MangleAtom("/explain"), "independent.md", ""}},
		{Predicate: "tool_registered", Args: []any{"test_generation_tool", int64(1)}},
		{Predicate: "tool_capability", Args: []any{"test_generation_tool", types.MangleAtom("/generation")}},
		{Predicate: "tool_description", Args: []any{"test_generation_tool", "scoped generation witness"}},
		{Predicate: "tool_registered", Args: []any{"test_validation_tool", int64(1)}},
		{Predicate: "tool_capability", Args: []any{"test_validation_tool", types.MangleAtom("/validation")}},
	}
	if err := kernel.AssertBatch(facts); err != nil {
		t.Fatal(err)
	}
	wanted := map[string][]types.Fact{}
	for _, fact := range facts[:4] {
		expected, err := kernel.Query(fact.Predicate)
		if err != nil || len(expected) != 1 {
			t.Fatalf("fixture setup: %s facts=%v err=%v", fact.Predicate, expected, err)
		}
		wanted[fact.Predicate] = expected
	}

	manager := coreshards.NewShardManager()
	manager.SetParentKernel(kernel)
	t.Cleanup(manager.StopAll)
	observed := make(chan shardRouteObservation, 1)
	manager.RegisterShard("scenario", func(id string, cfg types.ShardConfig) types.ShardAgent {
		agent := &routeIsolationAgent{
			BaseShardAgent: coreshards.NewBaseShardAgent(id, cfg), kernel: kernel, observed: observed,
		}
		return agent
	})
	caller := &types.SessionContext{
		UserIntent:     &types.StructuredIntent{Verb: "/implement", Target: "owned.go"},
		AvailableTools: []types.ToolInfo{{Name: "caller-owned"}},
	}
	if _, err := manager.SpawnWithContext(t.Context(), "scenario", "record the routed context", caller); err != nil {
		t.Fatal(err)
	}
	for _, predicate := range []string{"current_intent", "current_shard_type", "current_time", "user_intent"} {
		actual, err := kernel.Query(predicate)
		if err != nil || !reflect.DeepEqual(actual, wanted[predicate]) {
			t.Errorf("spawn overwrote %s: got %v, want %v, err=%v", predicate, actual, wanted[predicate], err)
		}
	}
	if len(caller.AvailableTools) != 1 || caller.AvailableTools[0].Name != "caller-owned" {
		t.Errorf("spawn changed caller-owned tools: %+v", caller.AvailableTools)
	}
	select {
	case got := <-observed:
		if got.session == nil || got.session == caller || len(got.session.AvailableTools) != 1 ||
			got.session.AvailableTools[0].Name != "test_generation_tool" {
			t.Fatalf("spawn did not get its own intent-scoped catalog: %+v", got.session)
		}
		if !slices.ContainsFunc(got.contextRows, func(row types.Fact) bool {
			return types.ExtractString(row.Args[0]) == got.id && types.ExtractString(row.Args[1]) == "scoped generation witness"
		}) {
			t.Fatalf("live shard did not receive its own prompt fact: %+v", got.contextRows)
		}
	default:
		t.Fatal("spawn did not execute the registered agent")
	}
	manager.StopAll()
	if rows, err := kernel.Query("shard_route_intent"); err != nil || len(rows) != 0 {
		t.Fatalf("shard routing input leaked after completion: rows=%v err=%v", rows, err)
	}
}

type shardRouteObservation struct {
	id          string
	session     *types.SessionContext
	contextRows []types.Fact
}

type routeIsolationAgent struct {
	*coreshards.BaseShardAgent
	kernel   types.Kernel
	observed chan<- shardRouteObservation
}

func (a *routeIsolationAgent) Execute(context.Context, string) (string, error) {
	rows, err := a.kernel.Query("injectable_context")
	a.observed <- shardRouteObservation{id: a.GetID(), session: a.GetSessionContext(), contextRows: rows}
	return "observed", err
}
