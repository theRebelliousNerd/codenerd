package diff

import (
	"fmt"
	"strings"
	"testing"
)

func TestComputeDiff_EqualInputPreservesFlagsAndCounters(t *testing.T) {
	for _, disabled := range []bool{false, true} {
		for _, input := range []struct {
			name, content string
			binary, empty bool
		}{
			{name: "text", content: "same\nwithout final newline"},
			{name: "empty", empty: true},
			{name: "binary", content: "same\x00", binary: true},
		} {
			t.Run(fmt.Sprintf("%s/cache-disabled=%v", input.name, disabled), func(t *testing.T) {
				engine := NewEngineWith(Options{DisableCache: disabled, VerifyCacheContent: true})
				first := engine.ComputeDiff("old-a", "new-a", input.content, strings.Clone(input.content))
				second := engine.ComputeDiff("old-b", "new-b", input.content, strings.Clone(input.content))
				if first.OldPath != "old-a" || first.NewPath != "new-a" || second.OldPath != "old-b" || second.NewPath != "new-b" {
					t.Fatalf("wrong paths: %+v, %+v", first, second)
				}
				for _, value := range []*FileDiff{first, second} {
					if value.IsBinary != input.binary || value.IsNew != input.empty || value.IsDelete != input.empty || len(value.Hunks) != 0 ||
						(value.Hunks != nil) != input.binary {
						t.Fatalf("equal-input result: %+v", value)
					}
				}
				stats := engine.Stats()
				switch {
				case input.binary:
					if stats != (Stats{Binary: 2}) {
						t.Fatalf("binary counters: %+v", stats)
					}
				case disabled:
					if stats != (Stats{Computes: 2}) {
						t.Fatalf("uncached counters: %+v", stats)
					}
				default:
					wantBytes := int64(len("old-a") + len("new-a") + 2*len(input.content))
					want := Stats{Hits: 1, Misses: 1, Computes: 1, Entries: 1, Bytes: wantBytes}
					if stats != want {
						t.Fatalf("cached counters: %+v, want %+v", stats, want)
					}
				}
			})
		}
	}
}

func TestComputeDiff_OversizedMissDoesNotDisturbResidentOrder(t *testing.T) {
	engine := NewEngineWith(Options{MaxCacheEntries: 2, MaxCacheBytes: 2048, VerifyCacheContent: true})
	engine.ComputeDiff("f", "f", "a\n", "A\n")
	engine.ComputeDiff("f", "f", "b\n", "B\n")
	engine.ComputeDiff("f", "f", "a\n", "A\n")
	big := engine.ComputeDiff("f", "f", strings.Repeat("small\n", 300), strings.Repeat("large\n", 300))
	if len(big.Hunks) == 0 || engine.Stats().Entries != 2 || engine.Stats().Evicted != 0 {
		t.Fatalf("oversized computation lost output or evicted a resident: %+v", engine.Stats())
	}
	engine.ComputeDiff("f", "f", "c\n", "C\n")
	before := engine.Stats()
	got := engine.ComputeDiff("different", "paths", "a\n", "A\n")
	after := engine.Stats()
	if got.OldPath != "different" || got.NewPath != "paths" || after.Hits != before.Hits+1 {
		t.Fatalf("MRU result lost after oversized computation: %+v, %+v", got, after)
	}
	before = engine.Stats()
	engine.ComputeDiff("f", "f", "b\n", "B\n")
	if engine.Stats().Misses != before.Misses+1 {
		t.Fatal("the previous LRU entry was not evicted")
	}
}
