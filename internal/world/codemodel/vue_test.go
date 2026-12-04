package codemodel

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

type vueOracleBlock struct {
	Tag, Name, Source string
	Start, End        int
}

// vueCompilerFixtures records top-level source extents from the SFC-mode AST
// used by @vue/compiler-sfc 3.5.47, including explicitly terminated occurrences
// that its final descriptor rejects as duplicates or omits because empty.
var vueCompilerFixtures = map[string]struct {
	Source  string
	Blocks  []vueOracleBlock
	Partial bool
}{
	"authored.vue": {
		Source: `<docs lang="md"><template>not a template</template><script>not a script</script></docs>
<template lang='pug'>
main
  p literal nested <style> here
</template>
<template />
<script/>
<script setup />
<style></style>
`,
		Blocks: []vueOracleBlock{
			{"template", "template", "<template lang='pug'>\nmain\n  p literal nested <style> here\n</template>", 88, 158},
			{"template", "template", "<template />", 159, 171},
			{"script", "script", "<script/>", 172, 181},
			{"script", "script_setup", "<script setup />", 182, 198},
			{"style", "style", "<style></style>", 199, 214},
		},
	},
	"blocks.vue": {
		Source: `<!-- café 😀 <script>comment only</script> -->
<template data-title="a > b">
  <main><input disabled><template v-if="on"><script>nested</script></template>
    {{ "</template><style>interpolation only</style>" }}
    <textarea>{{ "</textarea></template><style>also hidden</style>" }}</textarea>
  </main>
</template>
<script lang="ts">
const fake = "<style scoped>raw</style>";
</script>
<script setup lang=ts>const n = 1</script>
<style scoped>p { color: red }</style>
<style scoped=""></style>
<style src="./shared.css" />
`,
		Blocks: []vueOracleBlock{
			{"template", "template", "<template data-title=\"a > b\">\n  <main><input disabled><template v-if=\"on\"><script>nested</script></template>\n    {{ \"</template><style>interpolation only</style>\" }}\n    <textarea>{{ \"</textarea></template><style>also hidden</style>\" }}</textarea>\n  </main>\n</template>", 50, 319},
			{"script", "script", "<script lang=\"ts\">\nconst fake = \"<style scoped>raw</style>\";\n</script>", 320, 390},
			{"script", "script_setup", "<script setup lang=ts>const n = 1</script>", 391, 433},
			{"style", "style_scoped", "<style scoped>p { color: red }</style>", 434, 472},
			{"style", "style_scoped", "<style scoped=\"\"></style>", 473, 498},
			{"style", "style", "<style src=\"./shared.css\" />", 499, 527},
		},
	},
	"partial.vue": {
		Source: `<style>.ok { color: red }</style>
<template><main>unfinished
`,
		Blocks: []vueOracleBlock{
			{"style", "style", "<style>.ok { color: red }</style>", 0, 33},
		},
		Partial: true,
	},
	"tokenizer.vue": {
		Source: `<template lang="h&#116;ml">
  <svg><foreignObject><div title=">"><slot /></div></foreignObject></svg>
  <math><mtext><textarea>{{ "</template><style>still nested</style>" }}</textarea></mtext></math>
  <div v-pre><p>{{literal}}</p></div>
  <stYLE>p { content: "</template><script>not a block</script>" }</style>
</template >
<script setup lang="ts"></SCRIPT>
<script setup src="another.ts" />
`,
		Blocks: []vueOracleBlock{
			{"template", "template", "<template lang=\"h&#116;ml\">\n  <svg><foreignObject><div title=\">\"><slot /></div></foreignObject></svg>\n  <math><mtext><textarea>{{ \"</template><style>still nested</style>\" }}</textarea></mtext></math>\n  <div v-pre><p>{{literal}}</p></div>\n  <stYLE>p { content: \"</template><script>not a block</script>\" }</style>\n</template >", 0, 324},
			{"script", "script_setup", "<script setup lang=\"ts\"></SCRIPT>", 325, 358},
			{"script", "script_setup", "<script setup src=\"another.ts\" />", 359, 392},
		},
	},
}

func TestVueWrittenBlocksMatchCompilerOracle(t *testing.T) {
	for name, fixture := range vueCompilerFixtures {
		t.Run(name, func(t *testing.T) {
			model, ok := ParseRootForStructure(name, name, "", strings.ReplaceAll(fixture.Source, "\n", "\r\n"))
			require.True(t, ok)
			require.Equal(t, LangVue, model.Language)
			require.Len(t, model.Elements, len(fixture.Blocks))
			require.Empty(t, model.Imports)
			counts := make(map[string]int)
			for _, expected := range fixture.Blocks {
				counts[expected.Name]++
			}
			order := make(map[string]int)
			for i, expected := range fixture.Blocks {
				element := &model.Elements[i]
				order[expected.Name]++
				key := expected.Name
				if counts[key] > 1 {
					key = fmt.Sprintf("%s#%d", key, order[key])
				}
				require.Equal(t, key, element.Key)
				require.Equal(t, expected.Name, element.Name)
				require.Equal(t, Kind("vue_"+expected.Tag), element.Kind)
				require.Equal(t, expected.Start, element.Start)
				require.Equal(t, expected.End, element.End)
				require.Equal(t, expected.Source, model.Text(element))
				require.Equal(t, Revision(expected.Source), element.Revision)
				require.True(t, strings.HasPrefix(expected.Source, element.Signature))
			}
			if fixture.Partial {
				require.False(t, model.Parsed)
				require.NotEmpty(t, model.Errors)
			} else {
				require.True(t, model.Parsed, "%v", model.Errors)
			}
		})
	}
}
