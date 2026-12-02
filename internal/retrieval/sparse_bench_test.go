package retrieval

import (
	"fmt"
	"testing"
	"time"
)

func BenchmarkExtractKeywords(b *testing.B) {
	issueText := `
	We have an issue in internal/retrieval/sparse.go where the function ExtractKeywords is too slow.
	The regexp.MustCompile is called inside the function which parses the string for ClassName and other methodCall().
	Please fix the ValueError by using global variables.
	`
	b.ResetTimer()
	for b.Loop() {
		ExtractKeywords(issueText)
	}
}

func BenchmarkKeywordCache(b *testing.B) {
	cache := NewKeywordHitCache(32, time.Hour)
	epoch := cache.Begin("workspace")
	keys := make([]string, 32)
	hits := make([]KeywordHit, 24)
	for i := range hits {
		hits[i] = KeywordHit{FilePath: fmt.Sprintf("file%d.go", i), Context: "indexed line"}
	}
	for i := range keys {
		keys[i] = fmt.Sprintf("keyword%d", i)
		cache.Set(keys[i], keywordResult{hits: hits}, epoch)
	}
	b.Run("warm lookup", func(b *testing.B) {
		for b.Loop() {
			epoch, found, _, _ := cache.lookup("workspace", keys)
			if !cache.current(epoch) || len(found) != len(keys)*len(hits) {
				b.Fatal("incomplete warm lookup")
			}
		}
	})
	b.Run("unrelated file change", func(b *testing.B) {
		changed := func(hit KeywordHit) bool { return hit.FilePath == "other.go" }
		for b.Loop() {
			epoch, keys := cache.beginDelta()
			if n := cache.applyDelta(epoch, keys, changed, nil); n != 0 {
				b.Fatalf("unrelated edit changed %d entries", n)
			}
		}
	})
}
