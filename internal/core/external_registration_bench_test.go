package core

import (
	"testing"

	"codenerd/internal/store"

	"codeberg.org/TauCeti/mangle-go/analysis"
	"codeberg.org/TauCeti/mangle-go/ast"
)

func BenchmarkExternalPredicateRegistration(b *testing.B) {
	vs := NewVirtualStore(nil)
	pred := ast.PredicateSym{Symbol: "has_learned", Arity: 1}
	decl := &ast.Decl{
		DeclaredAtom: ast.NewQuery(pred),
		Descr: []ast.Atom{
			ast.NewAtom(ast.DescrExternal),
			ast.NewAtom(ast.DescrMode, ast.String(ast.OutputString)),
		},
	}
	k := &RealKernel{
		virtualStore: vs,
		programInfo:  &analysis.ProgramInfo{Decls: map[ast.PredicateSym]*ast.Decl{pred: decl}},
	}

	b.Run("bare_helper_unregistered", func(b *testing.B) {
		unregistered := ast.PredicateSym{Symbol: "no_virtual_provider", Arity: 1}
		unregisteredDecl := *decl
		unregisteredDecl.DeclaredAtom = ast.NewQuery(unregistered)
		queryKernel := &RealKernel{
			virtualStore: vs,
			programInfo:  &analysis.ProgramInfo{Decls: map[ast.PredicateSym]*ast.Decl{unregistered: &unregisteredDecl}},
		}
		b.ReportAllocs()
		for b.Loop() {
			rows, handled, err := queryKernel.queryBareEnumerableExternal(unregistered)
			if err != nil || handled || len(rows) != 0 {
				b.Fatalf("unregistered live query = %v, %t, %v", rows, handled, err)
			}
		}
	})
	b.Run("evaluation_one_decl", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if opts := k.externalPredicateOptionsLocked(); len(opts) != 1 {
				b.Fatalf("evaluation options = %d, want 1", len(opts))
			}
		}
	})
	b.Run("public_query", func(b *testing.B) {
		db, err := store.NewLocalStore(":memory:")
		if err != nil {
			b.Fatal(err)
		}
		b.Cleanup(func() { _ = db.Close() })
		if err := db.StoreFact("bench_example", []any{"sample"}, "fact", 0); err != nil {
			b.Fatal(err)
		}
		kernel, err := NewRealKernelWithWorkspace(b.TempDir())
		if err != nil {
			b.Fatal(err)
		}
		live := NewVirtualStore(nil)
		live.SetLocalDB(db)
		kernel.SetVirtualStore(live)
		query := func() {
			rows, err := kernel.Query("has_learned")
			if err != nil || len(rows) != 1 || rows[0].Args[0] != "bench_example" {
				b.Fatalf("live query = %v, %v", rows, err)
			}
		}
		query() // Warm the kernel's evaluation and bare declaration index.
		b.ReportAllocs()
		for b.Loop() {
			query()
		}
	})
}
