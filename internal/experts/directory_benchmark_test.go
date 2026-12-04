package experts

import (
	"fmt"
	"testing"

	"codenerd/internal/core"
	"codenerd/internal/types"
)

func BenchmarkReadDirectoryExpertRows(b *testing.B) {
	for _, size := range []int{4, 640, 2048} {
		b.Run(fmt.Sprintf("files_%d", size), func(b *testing.B) {
			k, err := core.NewRealKernel()
			if err != nil {
				b.Fatal(err)
			}
			const id = "expert_directory_benchmark"
			facts := []types.Fact{
				{Predicate: "shard_agent", Args: []any{AgentAtom("GoExpert")}},
				{Predicate: "shard_agent_domain", Args: []any{AgentAtom("GoExpert"), types.MangleAtom("/go"), types.MangleAtom("/registry")}},
				{Predicate: "expert_task", Args: []any{id, types.MangleAtom("/fix")}},
				{Predicate: "expert_task_target", Args: []any{id, "src"}},
			}
			for i := range size {
				path := fmt.Sprintf("src/example_%05d.go", i)
				facts = append(facts,
					types.Fact{Predicate: "file_dir", Args: []any{path, "src"}},
					types.Fact{Predicate: "file_topology", Args: []any{path, "hash", types.MangleAtom("/go"), int64(1), types.MangleAtom("/false")}})
			}
			if err := k.AssertBatch(facts); err != nil {
				b.Fatal(err)
			}
			rows, err := k.Query("expert_file")
			if err != nil || len(rows) != size {
				b.Fatalf("%d kernel-derived files, want %d: %v", len(rows), size, err)
			}
			b.ReportAllocs()
			for b.Loop() {
				sel, err := read(k, id)
				if err != nil || len(sel.Needs) != 1 || len(sel.Needs[0].Files) != size || sel.Needs[0].Files[0] != "src/example_00000.go" {
					b.Fatalf("failed to collect %d paths, err %v", size, err)
				}
			}
		})
	}
}
