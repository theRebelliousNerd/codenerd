package codemodel

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestNPMManifestWrittenMembers(t *testing.T) {
	src := `{"scripts":{"build":"first","bu\u0069ld":` + "\r\n" +
		`"second","a:b#1":"third","nonstring":{"nested":"hidden"}},"dependencies":{"@scope/pkg":"workspace:*"},` + "\r\n" +
		`"scripts":{"build":"fourth"},"devDependencies":{"d":"1"},"peerDependencies":{"p":"2"},` +
		`"optionalDependencies":{"o":"3"},"config":{"scripts":{"hidden":"never"}}}`
	model, ok := Parse("packages/web/package.json", src)
	require.True(t, ok)
	require.True(t, model.Parsed)
	want := []struct {
		key, body  string
		start, end int
		kind       Kind
	}{
		{"scripts.build#1", `"build":"first"`, 1, 1, KindNPMScript},
		{"scripts.build#2", `"bu\u0069ld":` + "\n" + `"second"`, 1, 2, KindNPMScript},
		{"scripts.a%3Ab%231", `"a:b#1":"third"`, 2, 2, KindNPMScript},
		{"dependencies.%40scope%2Fpkg", `"@scope/pkg":"workspace:*"`, 2, 2, KindNPMDependency},
		{"scripts.build#3", `"build":"fourth"`, 3, 3, KindNPMScript},
		{"devDependencies.d", `"d":"1"`, 3, 3, KindNPMDependency},
		{"peerDependencies.p", `"p":"2"`, 3, 3, KindNPMDependency},
		{"optionalDependencies.o", `"o":"3"`, 3, 3, KindNPMDependency},
	}
	require.Len(t, model.Elements, len(want))
	for i, w := range want {
		e := &model.Elements[i]
		require.Equal(t, w.key, e.Key)
		require.Equal(t, w.body, model.Text(e))
		require.Equal(t, w.start, e.StartLine)
		require.Equal(t, w.end, e.EndLine)
		require.Equal(t, w.kind, e.Kind)
		require.Equal(t, e, model.Lookup(w.key)[0])
		require.Equal(t, Revision(w.body), e.Revision)
	}
	require.Len(t, model.Lookup("build"), 3)
	require.Len(t, model.Lookup("scripts.build"), 3)
	for _, name := range []string{"Package.json", "package-lock.json", "other.json", ".nerd/config.json"} {
		_, ok := Parse(name, src)
		require.False(t, ok, name)
	}
}

func TestNPMManifestInvalidAndExcessiveInputs(t *testing.T) {
	for _, src := range []string{
		`{"scripts":{"test":"ok"},}`,
		"{\"scripts\":{\"test\":\"ok\"},\n\"bad\": @}",
		`{"scripts":{"test":"ok"}} {}`,
		`[{"scripts":{"test":"ok"}}]`,
		`{"scripts":{"test":"ok"}`,
		"{\"scripts\":{\"test\":\"\xff\"}}",
		"{\"scripts\":{" + fmt.Sprintf("%q", strings.Repeat("x", maxNPMManifestNameBytes+1)) + ":\"ok\"}}",
		"{\"scripts\":{" + strings.Repeat("\"test\":\"ok\",", maxNPMManifestEntries) + "\"last\":\"ok\"}}",
		strings.Repeat(" ", MaxNPMManifestBytes+1),
	} {
		model, ok := Parse("package.json", src)
		require.True(t, ok)
		require.False(t, model.Parsed, "%s", model.Errors)
		require.Empty(t, model.Elements)
		require.NotEmpty(t, model.Errors)
	}
	model, _ := Parse("package.json", "{\"scripts\":{\"test\":\"ok\"},\n\"bad\": @}")
	require.Equal(t, 2, model.Errors[0].Line)
	require.Equal(t, 8, model.Errors[0].Column)
}

func BenchmarkNPMManifestProjection(b *testing.B) {
	for _, entries := range []int{16, 256, 512} {
		var members []string
		for i := range entries {
			members = append(members, fmt.Sprintf("\"module-%d\":\"^1.0.0\"", i))
		}
		src := "{\"dependencies\":{" + strings.Join(members, ",") + "}}"
		b.Run(fmt.Sprint(entries), func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(src)))
			for b.Loop() {
				Parse("package.json", src)
			}
		})
	}
}
