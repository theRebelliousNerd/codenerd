package core

import (
	"testing"

	"codenerd/internal/types"

	"codeberg.org/TauCeti/mangle-go/ast"
	"github.com/stretchr/testify/require"
)

func TestFilterMangleUpdates_GroundObservationDeclarationCompatibility(t *testing.T) {
	kernel := newRealKernelBase()
	kernel.AppendSchema(`
Decl packet_text(Key, State) bound [/string, /name].
Decl packet_choice(Key) bound [/name] bound [/string].
`)
	require.NoError(t, kernel.Evaluate())
	policy := MangleUpdatePolicy{AllowedPredicates: map[string]struct{}{"packet_text": {}, "packet_choice": {}}}
	updates := []string{
		`packet_text(/host, /ready).`,
		`packet_text("/quoted", /ready).`,
		`packet_choice(/label).`,
		`packet_choice("/label").`,
		`packet_text(Key, /ready).`,
		`packet_text(/first, /ready). packet_text(/second, /ready).`,
		`packet_text(/draft, /ready) :- packet_text(/host, /ready).`,
		`Decl packet_text(Key, State).`,
		`packet_text(/short).`,
		`packet_text("/label&note", /ready).`,
	}
	facts, blocked := FilterMangleUpdates(kernel, updates, policy)
	var positions []int
	for _, block := range blocked {
		positions = append(positions, block.Index)
	}
	require.Equal(t, []int{4, 5, 6, 7, 8, 9}, positions)
	require.Equal(t, []Fact{
		{Predicate: "packet_text", Args: []any{"/host", types.MangleAtom("/ready")}},
		{Predicate: "packet_text", Args: []any{types.MangleString("/quoted"), types.MangleAtom("/ready")}},
		{Predicate: "packet_choice", Args: []any{types.MangleAtom("/label")}},
		{Predicate: "packet_choice", Args: []any{types.MangleString("/label")}},
	}, facts)
	require.NoError(t, kernel.AssertBatch(facts))
	ready, err := ast.Name("/ready")
	require.NoError(t, err)
	label, err := ast.Name("/label")
	require.NoError(t, err)
	for _, fixture := range []struct {
		query string
		want  []ast.Atom
	}{
		{"packet_text", []ast.Atom{
			ast.NewAtom("packet_text", ast.String("/host"), ready),
			ast.NewAtom("packet_text", ast.String("/quoted"), ready),
		}},
		{"packet_choice", []ast.Atom{
			ast.NewAtom("packet_choice", label),
			ast.NewAtom("packet_choice", ast.String("/label")),
		}},
	} {
		_, err := kernel.queryContext(t.Context(), fixture.query, func(_ []Fact, observed []ast.Atom) error {
			require.ElementsMatch(t, fixture.want, observed)
			return nil
		})
		require.NoError(t, err)
	}
	generic, err := ParseGroundFactString(`packet_text(/host, /ready)`)
	require.NoError(t, err)
	require.Equal(t, []any{types.MangleAtom("/host"), types.MangleAtom("/ready")}, generic.Args)
}
