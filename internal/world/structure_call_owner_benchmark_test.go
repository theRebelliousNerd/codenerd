package world

import (
	"fmt"
	"strings"
	"testing"
)

func BenchmarkStructureCallOwnerParse(b *testing.B) {
	for _, tc := range []struct {
		name string
		path string
		n    int
	}{
		{name: "GoSmall", path: "api.go", n: 4},
		{name: "GoGenerated", path: "api.go", n: 2400},
		{name: "TypeScriptSmall", path: "api.ts", n: 4},
		{name: "TypeScriptGenerated", path: "api.ts", n: 2400},
	} {
		b.Run(tc.name, func(b *testing.B) {
			var source strings.Builder
			if tc.path == "api.go" {
				source.WriteString("package api\n")
				for i := range tc.n {
					fmt.Fprintf(&source, "func route%d() int { return wrap(fetch(%d), decode(fetch(%d))) }\n", i, i, i)
				}
			} else {
				source.WriteString("class API {\n")
				for i := range tc.n {
					fmt.Fprintf(&source, "  route%d(): number { return wrap(fetch(%d), decode(fetch(%d))) }\n", i, i, i)
				}
				source.WriteString("}\n")
			}
			data := []byte(source.String())
			path := "/workspace/" + tc.path
			b.SetBytes(int64(len(data)))
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				result := parseStructSource(data, path, tc.path, "fixture", nil)
				if !result.parsed || len(result.calls) != tc.n*4 {
					b.Fatalf("parsed=%v calls=%d", result.parsed, len(result.calls))
				}
			}
		})
	}
}
