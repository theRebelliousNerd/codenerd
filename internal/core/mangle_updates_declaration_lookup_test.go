package core

import (
	"testing"

	"codeberg.org/TauCeti/mangle-go/ast"
	"github.com/stretchr/testify/require"
)

func TestValidatePredicateDeclarationFindsDeclaredArity(t *testing.T) {
	kernel := newRealKernelBase()
	kernel.AppendSchema(`
Decl packet_arity(Value) bound [/name].
Decl packet_arity(Key, Value) bound [/string, /number].
`)
	require.NoError(t, kernel.Evaluate())

	for range 20 {
		for _, arity := range []int{1, 2} {
			decl, reason := validatePredicateDeclaration(kernel, "packet_arity", arity)
			require.Empty(t, reason)
			require.NotNil(t, decl)
			require.Equal(t, ast.PredicateSym{Symbol: "packet_arity", Arity: arity}, decl.DeclaredAtom.Predicate)
		}

		decl, reason := validatePredicateDeclaration(kernel, "packet_arity", 3)
		require.Nil(t, decl)
		require.Equal(t, "arity mismatch: packet_arity expects 1 args (got 3)", reason)
	}
	decl, reason := validatePredicateDeclaration(kernel, "packet_absent", 1)
	require.Nil(t, decl)
	require.Equal(t, `predicate "packet_absent" not declared`, reason)
}

func BenchmarkValidatePredicateDeclarationRealCorpus(b *testing.B) {
	kernel, err := NewRealKernelWithWorkspace(b.TempDir())
	require.NoError(b, err)
	b.Logf("analyzed declarations: %d", len(kernel.GetProgramInfo().Decls))

	b.Run("declared", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			decl, reason := validatePredicateDeclaration(kernel, "task_status", 2)
			if decl == nil || reason != "" {
				b.Fatalf("declared task_status: %s", reason)
			}
		}
	})
	b.Run("wrong_arity", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			decl, reason := validatePredicateDeclaration(kernel, "task_status", 1)
			if decl != nil || reason == "" {
				b.Fatal("wrong arity was accepted")
			}
		}
	})
}
