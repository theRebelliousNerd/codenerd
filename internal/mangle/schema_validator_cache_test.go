package mangle

import (
	"fmt"
	"strings"
	"sync"
	"testing"
)

func TestSchemaDeclCache_ReusesSchemasScan(t *testing.T) {
	schemas := "Decl foo_bar(X, Y)\nDecl baz_qux(X)\nfoo_bar(1, 2).\n"
	// First validator populates the process cache.
	first := NewSchemaValidator(schemas, "learned_head_one(X) :- foo_bar(X, _).")
	if err := first.LoadDeclaredPredicates(); err != nil {
		t.Fatalf("first load failed: %v", err)
	}
	if !first.IsDeclared("foo_bar") || !first.IsDeclared("baz_qux") {
		t.Fatalf("first validator missing schemas decls: %v", first.GetDeclaredPredicates())
	}

	key := schemas
	if _, ok := cachedSchemaDecls(key); !ok {
		t.Fatalf("expected schemas scan to be cached")
	}

	// Second validator with identical schemas but different learned text must
	// reuse the cached schemas scan and still pick up its own learned heads.
	second := NewSchemaValidator(schemas, "other_learned_head(X) :- baz_qux(X).")
	if err := second.LoadDeclaredPredicates(); err != nil {
		t.Fatalf("second load failed: %v", err)
	}
	if !second.IsDeclared("foo_bar") || !second.IsDeclared("baz_qux") {
		t.Fatalf("cached load missing schemas decls: %v", second.GetDeclaredPredicates())
	}
	if !second.IsDeclared("other_learned_head") {
		t.Fatalf("second validator missing its own learned head")
	}
	if second.IsDeclared("learned_head_one") {
		t.Fatalf("learned heads leaked across validators via schemas cache")
	}
}

func TestSchemaDeclCache_DistinctSchemasDoNotCollide(t *testing.T) {
	a := "Decl alpha_pred(X)\n"
	b := "Decl beta_pred(X)\n"
	va := NewSchemaValidator(a, "")
	if err := va.LoadDeclaredPredicates(); err != nil {
		t.Fatalf("load a failed: %v", err)
	}
	vb := NewSchemaValidator(b, "")
	if err := vb.LoadDeclaredPredicates(); err != nil {
		t.Fatalf("load b failed: %v", err)
	}
	if !va.IsDeclared("alpha_pred") || va.IsDeclared("beta_pred") {
		t.Fatalf("schemas cache collision for a: %v", va.GetDeclaredPredicates())
	}
	if !vb.IsDeclared("beta_pred") || vb.IsDeclared("alpha_pred") {
		t.Fatalf("schemas cache collision for b: %v", vb.GetDeclaredPredicates())
	}
}

func TestSchemaDeclCache_SchemasParseErrorReturnsWrapped(t *testing.T) {
	bad := "Decl broken_cache_err_pred(X, Y\n"
	sv := NewSchemaValidator(bad, "")
	err := sv.LoadDeclaredPredicates()
	if err == nil {
		t.Fatalf("expected schemas parse error for unclosed Decl, got nil")
	}
	if _, ok := cachedSchemaDecls(bad); ok {
		t.Fatalf("failed schemas scan must not be cached")
	}
	sv2 := NewSchemaValidator(bad, "")
	if err2 := sv2.LoadDeclaredPredicates(); err2 == nil {
		t.Fatalf("expected retry of bad schemas to fail, got nil")
	}
}

func BenchmarkSchemaDeclCache_ColdVsWarm(b *testing.B) {
	buildSchemas := func(tag string, n int) string {
		var sb strings.Builder
		for i := 0; i < n; i++ {
			sb.WriteString("Decl bench_pred_" + tag + "_" + string(rune('a'+i%26)) + "_" + string(rune('a'+(i/26)%26)) + "(X, Y)\n")
		}
		return sb.String()
	}
	b.Run("cold_miss", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			schemas := buildSchemas("cold"+string(rune('0'+i%10))+string(rune('0'+(i/10)%10))+string(rune('0'+(i/100)%10)), 500)
			sv := NewSchemaValidator(schemas, "")
			if err := sv.LoadDeclaredPredicates(); err != nil {
				b.Fatalf("cold load failed: %v", err)
			}
		}
	})
	b.Run("warm_hit", func(b *testing.B) {
		schemas := buildSchemas("warm", 500)
		seed := NewSchemaValidator(schemas, "")
		if err := seed.LoadDeclaredPredicates(); err != nil {
			b.Fatalf("seed load failed: %v", err)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			sv := NewSchemaValidator(schemas, "warm_learned_head(X) :- bench_pred_warm_a_a(X, _).")
			if err := sv.LoadDeclaredPredicates(); err != nil {
				b.Fatalf("warm load failed: %v", err)
			}
		}
	})
}

func TestSchemaDeclCache_PreconfiguredArityStaysOnItsValidator(t *testing.T) {
	const source = "Decl cache_local_value(Value).\nDecl cache.qualified(Value).\nDecl cache.qualified(Value, Unit)."
	first := NewSchemaValidator(source, "first_cache_note(1).")
	first.SetPredicateArity("local_only_cache_arity", 3)
	if err := first.LoadDeclaredPredicates(); err != nil {
		t.Fatal(err)
	}
	if first.GetArity("local_only_cache_arity") != 3 {
		t.Fatal("the first validator lost its own arity")
	}
	second := NewSchemaValidator(source, "second_cache_note(1).")
	if err := second.LoadDeclaredPredicates(); err != nil {
		t.Fatal(err)
	}
	if second.GetArity("local_only_cache_arity") != -1 || second.IsDeclared("first_cache_note") || !second.IsDeclared("second_cache_note") {
		t.Fatalf("the second validator inherited local state: %+v", second)
	}
	for _, body := range []string{"cache.qualified(1)", "cache.qualified(1, 2)"} {
		if err := second.ValidateRule("cache_result() :- " + body + "."); err != nil {
			t.Fatalf("qualified cache inventory rejected %s: %v", body, err)
		}
	}
}

func TestSchemaDeclCache_DuplicateStoreKeepsFullInventory(t *testing.T) {
	schemaDeclCache.Lock()
	previous := schemaDeclCache.entries
	schemaDeclCache.entries = make(map[string]schemaDeclCacheEntry)
	schemaDeclCache.Unlock()
	t.Cleanup(func() {
		schemaDeclCache.Lock()
		schemaDeclCache.entries = previous
		schemaDeclCache.Unlock()
	})

	for index := range schemaDeclCacheMax {
		key := fmt.Sprintf("Decl cache_bound_%d(Value).", index)
		if err := NewSchemaValidator(key, "").LoadDeclaredPredicates(); err != nil {
			t.Fatal(err)
		}
	}
	key := "Decl cache_bound_0(Value)."
	storeSchemaDecls(key, map[string]bool{"cache_bound_0": true}, map[string]int{"cache_bound_0": 1}, nil)
	if _, ok := cachedSchemaDecls("Decl cache_bound_1(Value)."); !ok {
		t.Error("a duplicate store cleared unrelated entries at capacity")
	}
	const newKey = "Decl cache_bound_new(Value)."
	if err := NewSchemaValidator(newKey, "").LoadDeclaredPredicates(); err != nil {
		t.Fatal(err)
	}
	if _, ok := cachedSchemaDecls(newKey); !ok {
		t.Error("a distinct insertion at capacity failed to install its inventory")
	}
	schemaDeclCache.Lock()
	defer schemaDeclCache.Unlock()
	if len(schemaDeclCache.entries) > schemaDeclCacheMax {
		t.Errorf("cache bound exceeded: %d", len(schemaDeclCache.entries))
	}
}

func TestSchemaDeclCache_ConcurrentValidatorsKeepDistinctInventories(t *testing.T) {
	var workers sync.WaitGroup
	start := make(chan struct{})
	for i := range 16 {
		workers.Go(func() {
			<-start
			name := fmt.Sprintf("concurrent_schema_%d", i%2)
			other := fmt.Sprintf("concurrent_schema_%d", 1-i%2)
			local := fmt.Sprintf("concurrent_learned_%d", i)
			v := NewSchemaValidator("Decl "+name+"(X).", local+"(1).")
			v.SetPredicateArity("private_concurrent_arity", i+1)
			if err := v.LoadDeclaredPredicates(); err != nil {
				t.Errorf("worker %d: %v", i, err)
				return
			}
			if !v.IsDeclared(name) || v.IsDeclared(other) || !v.IsDeclared(local) || v.GetArity("private_concurrent_arity") != i+1 {
				t.Errorf("worker %d received another validator's inventory", i)
			}
			if got := len(v.GetDeclaredPredicates()); got != 2 {
				t.Errorf("worker %d: %d declared heads, want 2", i, got)
			}
		})
	}
	close(start)
	workers.Wait()
	for i := range 2 {
		v := NewSchemaValidator(fmt.Sprintf("Decl concurrent_schema_%d(X).", i), "")
		if err := v.LoadDeclaredPredicates(); err != nil {
			t.Fatal(err)
		}
		if got := len(v.GetDeclaredPredicates()); got != 1 || v.GetArity("private_concurrent_arity") != -1 {
			t.Fatalf("warm validator %d inherited local state: %+v", i, v)
		}
	}
}
