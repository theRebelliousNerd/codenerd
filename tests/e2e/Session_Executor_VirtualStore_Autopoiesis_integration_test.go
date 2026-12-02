//go:build integration

package e2e_test

import (
	"context"
	"testing"

	"codenerd/internal/core"

	"github.com/stretchr/testify/require"
)

// The generated-tool session pipeline is exercised by
// TestE2E_ProductionGeneratedPipeline_* using BootCortexWithConfig. These tests
// verify the parser and query contract for facts asserted at that boundary.
func TestE2E_KernelFactBoundary(t *testing.T) {
	kernel, err := core.NewRealKernel()
	require.NoError(t, err)
	kernel.AppendSchema("Decl fixture_boundary_value(Key, Value) bound [/string, /string].")
	require.Empty(t, scenarioStateRows(t, kernel, "fixture_boundary_value"))

	for _, input := range []string{
		`fixture_boundary_value("first", "retained")`,
		`fixture_boundary_value("second", "control")`,
	} {
		fact, err := core.ParseFactString(input)
		require.NoError(t, err)
		require.NoError(t, kernel.Assert(fact))
	}

	t.Run("pattern returns only the exact declared tuple", func(t *testing.T) {
		want := []core.Fact{{Predicate: "fixture_boundary_value", Args: []any{"first", "retained"}}}
		require.Equal(t, want, scenarioStateRows(t, kernel, `fixture_boundary_value("first", Value)`))
		require.Empty(t, scenarioStateRows(t, kernel, `fixture_boundary_value("missing", Value)`))
		require.Len(t, scenarioStateRows(t, kernel, "fixture_boundary_value"), 2)
	})

	t.Run("malformed input and canceled read preserve the valid generation", func(t *testing.T) {
		_, err := core.ParseFactString(`fixture_boundary_value("first", "retained").`)
		require.Error(t, err)

		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		rows, err := kernel.QueryContext(ctx, `fixture_boundary_value("first", Value)`)
		require.ErrorIs(t, err, context.Canceled)
		require.Empty(t, rows)

		want := []core.Fact{{Predicate: "fixture_boundary_value", Args: []any{"second", "control"}}}
		require.Equal(t, want, scenarioStateRows(t, kernel, `fixture_boundary_value("second", Value)`))
		require.Len(t, scenarioStateRows(t, kernel, "fixture_boundary_value"), 2)
	})
}
