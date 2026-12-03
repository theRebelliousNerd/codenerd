//go:build integration

package e2e_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"codenerd/internal/core"
	"codenerd/internal/perception"
	"codenerd/internal/session"
)

func TestE2E_IntentRouting_SpawnerAgentType_CategoryMapping(t *testing.T) {
	spawner, _ := newIntentRoutingSpawner(t)
	cases := []struct {
		category string
		wantType session.SubAgentType
	}{
		{"/system", session.SubAgentTypeSystem},
		{"/mutation", session.SubAgentTypeEphemeral},
		{"/query", session.SubAgentTypeEphemeral},
		{"/instruction", session.SubAgentTypeEphemeral},
		{"", session.SubAgentTypeEphemeral},
		{"/unknown", session.SubAgentTypeEphemeral},
	}
	for _, tc := range cases {
		t.Run("category_"+tc.category, func(t *testing.T) {
			intent := perception.Intent{Category: tc.category, Verb: "/review"}
			metrics := registerIntentRoutingCase(t, spawner, intent)
			require.Equal(t, tc.wantType, metrics.Type)
			require.Equal(t, "reviewer", metrics.Name)
		})
	}
	require.Len(t, spawner.GetMetrics(), len(cases))
}

func TestE2E_IntentRouting_UnassignedVerbsAndNamedIdentity(t *testing.T) {
	spawner, _ := newIntentRoutingSpawner(t)
	require.True(t, perception.IsTaxonomyVerb("/explain"))
	const unlisted = "/routing_fixture/unlisted"
	require.False(t, perception.IsTaxonomyVerb(unlisted))
	for _, tc := range []struct{ verb, wantName string }{
		{"/explain", "executor"},
		{unlisted, "executor"},
		{"/Routing_Fixture_Agent", "routing_fixture_agent"},
	} {
		t.Run(tc.verb, func(t *testing.T) {
			metrics := registerIntentRoutingCase(t, spawner, perception.Intent{Category: "/query", Verb: tc.verb})
			require.Equal(t, tc.wantName, metrics.Name)
			require.Equal(t, session.SubAgentTypeEphemeral, metrics.Type)
		})
	}
}

func TestE2E_IntentRouting_InvalidOrCanceledRequestLeavesNoWorker(t *testing.T) {
	spawner, kernel := newIntentRoutingSpawner(t)
	base := session.NewExecutor(kernel, nil, nil, nil, nil, nil)
	jit := session.NewJITExecutor(base, spawner, nil)
	for _, verb := range []string{"", "not a valid persona"} {
		result, err := jit.ExecuteObserved(t.Context(), session.TaskRequest{IntentVerb: verb, Task: "Review the fixture"})
		require.ErrorContains(t, err, "invalid intent verb")
		require.Empty(t, result)
	}

	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	worker, err := spawner.SpawnForIntent(canceled, perception.Intent{Category: "/query", Verb: "/review"}, "Review the fixture")
	require.ErrorIs(t, err, context.Canceled)
	require.Nil(t, worker)
	require.Empty(t, spawner.GetMetrics())
}

// This fixture registers real agents and observes routing metadata before Run.
// It supplies no model, tool registry, or config factory.
func newIntentRoutingSpawner(t *testing.T) (*session.Spawner, *core.RealKernel) {
	t.Helper()
	kernel, err := core.NewRealKernelWithWorkspace(t.TempDir())
	require.NoError(t, err)
	spawner := session.NewSpawner(kernel, nil, nil, nil, nil, nil, session.DefaultSpawnerConfig())
	return spawner, kernel
}

func registerIntentRoutingCase(t *testing.T, spawner *session.Spawner, intent perception.Intent) session.SubAgentMetrics {
	t.Helper()
	agent, err := spawner.SpawnForIntent(t.Context(), intent, "Review the fixture")
	require.NoError(t, err)
	require.NotNil(t, agent)
	registered, found := spawner.Get(agent.GetID())
	require.True(t, found)
	require.Same(t, agent, registered)
	metrics := registered.GetMetrics()
	require.Equal(t, session.SubAgentStateIdle, metrics.State)
	require.Zero(t, metrics.TurnCount)
	return metrics
}
