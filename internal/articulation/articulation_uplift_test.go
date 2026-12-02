package articulation

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"codenerd/internal/types"
)

func feed(t *testing.T, chunks []string) (string, *StreamParser) {
	t.Helper()
	p := NewStreamParser()
	var out string
	for _, c := range chunks {
		part := p.ProcessChunk(c)
		if !utf8.ValidString(part) {
			t.Fatalf("incremental emit is invalid UTF-8: %q", part)
		}
		out += part
	}
	return out, p
}

// A "surface_response" mentioned inside reasoning text is a decoy, not the
// key: the streamer must lock onto the top-level key only. (Closes the
// TEST_GAP decoy-marker item in stream_parser_test.go.)
func TestStreamParser_IgnoresDecoyMarker(t *testing.T) {
	out, _ := feed(t, []string{
		`{"control_packet":{"decision_summary":"I will write \"surface_response\": \"decoy\" later"},`,
		`"surface_response":"real deal"}`,
	})
	if out != "real deal" {
		t.Errorf("streamed = %q, want %q", out, "real deal")
	}
}

// Provider chunk boundaries are arbitrary, including inside JSON object keys.
// Every partition through the surface key and its value separator must produce
// the same decoded surface as the complete response.
func TestStreamParser_RecognizesSurfaceKeyAcrossChunkBoundaries(t *testing.T) {
	raw := `{"control_packet":{"decision_summary":"\"surface_response\": \"decoy\""},"surface_response":"A\u00e9 says \"go\" \uD83D\uDE00"}`
	parsed, err := NewResponseProcessor().Process(raw)
	if err != nil {
		t.Fatalf("nonstream parse: %v", err)
	}
	want := parsed.Surface
	if want != `Aé says "go" 😀` {
		t.Fatalf("unexpected reference surface %q", want)
	}

	for split := 0; split <= len(raw); split++ {
		t.Run(fmt.Sprintf("split_%d", split), func(t *testing.T) {
			out, _ := feed(t, []string{raw[:split], raw[split:]})
			if out != want {
				t.Fatalf("streamed = %q, want %q", out, want)
			}
		})
	}

	// One-byte provider chunks exercise every possible boundary, including the
	// opening quote and escaped Unicode sequence.
	chunks := make([]string, len(raw))
	for i := 0; i < len(raw); i++ {
		chunks[i] = raw[i : i+1]
	}
	out, _ := feed(t, chunks)
	if out != want {
		t.Fatalf("one-byte chunks streamed %q, want %q", out, want)
	}
}

// \uXXXX escapes decode — even when the escape itself straddles two chunks —
// including astral-plane surrogate pairs.
func TestStreamParser_DecodesUnicodeEscapes(t *testing.T) {
	out, _ := feed(t, []string{
		`{"surface_response":"caf`,
		`é \u00e9 \uD83D`,
		`\uDE00 done"}`,
	})
	if out != "café é 😀 done" {
		t.Errorf("streamed = %q, want %q", out, "café é 😀 done")
	}
}

// A non-string surface value releases the match instead of streaming some
// later field's string under its name.
func TestStreamParser_NonStringValueStreamsNothing(t *testing.T) {
	tests := []struct {
		name string
		raw  string
	}{
		{name: "number value", raw: `{"surface_response": 123, "other": "nope"}`},
		{name: "missing colon", raw: `{"surface_response" "decoy", "other": "nope"}`},
		{name: "key-looking string value", raw: `{"other":"value" "surface_response":"nope"}`},
		{name: "key-looking array content", raw: `{"other":["first", "surface_response":"nope"]}`},
		{name: "nested key only", raw: `{"control_packet":{"surface_response":"decoy"},"other":"nope"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, _ := feed(t, []string{tt.raw[:len(tt.raw)/2], tt.raw[len(tt.raw)/2:]})
			if out != "" {
				t.Errorf("streamed = %q, want nothing", out)
			}
		})
	}
}

func TestScanJSONString_EscapesAndTruncation(t *testing.T) {
	raw := `{"k":"a\"b\né\u00e9\ud83d\ude00"}`
	open := strings.Index(raw, `:"`) + 1
	val, end, ok := scanJSONString(raw, open)
	if !ok {
		t.Fatal("valid string failed to scan")
	}
	if val != "a\"b\néé😀" {
		t.Errorf("scanned = %q, want decoded escapes", val)
	}
	if raw[end-1] != '"' {
		t.Errorf("end index %d does not sit past the closing quote", end)
	}
	if _, _, ok := scanJSONString(`{"k":"abc`, strings.Index(`{"k":"abc`, `:"`)+1); ok {
		t.Error("unterminated string: expected ok=false")
	}
	if _, _, ok := scanJSONString(`{"k":"ab\u00`, strings.Index(`{"k":"ab\u00`, `:"`)+1); ok {
		t.Error("truncated escape: expected ok=false")
	}
	if val, ok := scanJSONStringPrefix(`{"k":"ab\u00`, strings.Index(`{"k":"ab\u00`, `:"`)+1); !ok || val != "ab" {
		t.Errorf("prefix = %q, %v; want ab, true", val, ok)
	}
}

func TestPartialDisplaySkipsDecoyStrings(t *testing.T) {
	raw := `{"decision_summary":"note: \"surface_response\": \"decoy\" here","surface_response":"real"}`
	if got := readPartialDisplay(raw).surface; got != "real" {
		t.Errorf("matched %q, want real surface", got)
	}
	if got := readPartialDisplay(`{"a":"no key here"}`).surface; got != "" {
		t.Errorf("absent key matched %q", got)
	}
}

func TestSalvageSurface_SkipsDecoyAndDecodesEscapes(t *testing.T) {
	raw := `{"control_packet":{"decision_summary":"say \"surface_response\": \"decoy\""},"surface_response":"caf\u00e9 au lait is ready and`
	got := readPartialDisplay(raw).surface
	if !strings.HasPrefix(got, "café au lait") || !strings.HasSuffix(got, "[…truncated]") {
		t.Errorf("salvaged = %q, want the café prefix with truncation marker", got)
	}
	if strings.Contains(got, "decoy") {
		t.Errorf("salvaged the decoy: %q", got)
	}
}

// Ten thousand tiny envelopes must not become ten thousand parse attempts:
// the scanner keeps the tail and drops the head.
func TestFindJSONCandidates_CapsRichCandidates(t *testing.T) {
	var sb strings.Builder
	for i := 0; i < 200; i++ {
		sb.WriteString(`{"surface_response":"x"} `)
	}
	got := findJSONCandidates(sb.String())
	if len(got) != maxRichCandidates {
		t.Errorf("retained %d rich candidates, want %d", len(got), maxRichCandidates)
	}
}

// Around an atom's strings the emitter refuses the extended characters too;
// inside them it is the kernel gate's call (core's
// TestFilterMangleUpdates_ExtendedMetacharsInActionStrings).
func TestApplyCaps_RejectsExtendedShellMetachars(t *testing.T) {
	for _, atom := range []string{
		`run("a") && b.`,
		`run("a") > /tmp/x.`,
		`run("a") < /etc/passwd.`,
		`run("a") & b.`,
	} {
		raw := `{"control_packet":{` +
			`"intent_classification":{"category":"/query","verb":"/read","target":"t","confidence":0.9},` +
			`"mangle_updates":[` + fmt.Sprintf("%q", atom) + `],` +
			`"memory_operations":[],"self_correction":{"triggered":false},` +
			`"knowledge_requests":[],"decision_summary":"r",` +
			`"tool_requests":[]},` +
			`"surface_response":"ok"}`
		res := ProcessLLMResponse(raw)
		if res.Control == nil {
			t.Fatalf("atom %s: control is nil", atom)
		}
		for _, kept := range res.Control.MangleUpdates {
			if strings.Contains(kept, atom[:3]) {
				t.Errorf("atom %s survived caps; updates=%v warnings=%v", atom, res.Control.MangleUpdates, res.Warnings)
			}
		}
	}
}

func TestApplyConstitutionalOverride_NilEnvelope(t *testing.T) {
	if got := ApplyConstitutionalOverride(nil, []string{"a"}, "r"); got != nil {
		t.Errorf("nil envelope override = %+v, want nil", got)
	}
}

// The Ouroboros merge must not write into the caller's shared SessionContext.
func TestMapToPromptContext_DoesNotMutateCallerSession(t *testing.T) {
	pa, err := NewPromptAssembler(newMockKernel())
	if err != nil {
		t.Fatal(err)
	}
	shared := &types.SessionContext{ExtraContext: map[string]string{"keep": "v"}}
	_, err = pa.mapToPromptContext(map[string]any{
		"shard_id": "x-1", "shard_type": "coder",
		"session_ctx": shared, "tool_name": "counter",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(shared.ExtraContext) != 1 || shared.ExtraContext["keep"] != "v" {
		t.Errorf("caller session mutated: %v", shared.ExtraContext)
	}
}

func TestPromptAssemblerAdapter_NilSafety(t *testing.T) {
	var nilAdapter *PromptAssemblerAdapter
	if _, err := nilAdapter.AssembleSystemPrompt(t.Context(), "a", "b"); err == nil {
		t.Error("nil adapter: expected an error, got nil")
	}
	if NewPromptAssemblerAdapter(nil).JITReady() {
		t.Error("nil assembler: JITReady should be false")
	}
}

// Both "coder" and "/coder" compile to the same tag: "//coder" matches
// nothing downstream.
func TestToCompilationContext_ToleratesPrefixedShardType(t *testing.T) {
	pa, err := NewPromptAssembler(newMockKernel())
	if err != nil {
		t.Fatal(err)
	}
	for _, in := range []string{"coder", "/coder"} {
		cc := pa.toCompilationContext(&PromptContext{ShardID: "coder-1", ShardType: in})
		if cc.ShardType != "/coder" {
			t.Errorf("input %q -> ShardType %q, want /coder", in, cc.ShardType)
		}
	}
}

func TestStreamParser_HoldsSplitRune(t *testing.T) {
	raw := "界日常"
	var chunks []string
	for i := 0; i < len(raw); i++ {
		chunks = append(chunks, raw[i:i+1])
	}
	full := append([]string{`{"surface_response":"`}, append(chunks, `"}`)...)
	if out, _ := feed(t, full); out != raw {
		t.Errorf("streamed = %q, want %q", out, raw)
	}
}

func TestStreamParser_MatchesBatchReplacementForMalformedUTF8(t *testing.T) {
	raw := "{\"surface_response\":\"A界" + string([]byte{0xff, 0xe2, 0x82}) + "z\"}"
	parsed, err := NewResponseProcessor().Process(raw)
	if err != nil || parsed.Surface != "A界���z" {
		t.Fatalf("batch=%+v, %v, want standard JSON replacement per invalid byte", parsed, err)
	}
	for split := 0; split <= len(raw); split++ {
		if got, _ := feed(t, []string{raw[:split], raw[split:]}); got != parsed.Surface {
			t.Fatalf("split %d streamed %q, want %q", split, got, parsed.Surface)
		}
	}
}

func TestStreamParser_RetainsOnlyPendingTokenFromLargeChunk(t *testing.T) {
	p := NewStreamParser()
	const start = `{"control_packet":{"decision_summary":"`
	large := start + strings.Repeat("a", 2<<20) + `"},"surf`
	if got := p.ProcessChunk(large); got != "" || p.pending != `"surf` {
		t.Fatalf("first display length=%d, pending length=%d, want only the incomplete key", len(got), len(p.pending))
	}
	if got := p.ProcessChunk(`ace_response":"界\uD83D`); got != "界" || p.pending != `\uD83D` {
		t.Fatalf("display=%q pending=%q, want one rune and pending high surrogate", got, p.pending)
	}
	if got := p.ProcessChunk(`\uDE00"}`); got != "😀" || p.pending != "" {
		t.Fatalf("display=%q pending=%q, want final pair and no retained token", got, p.pending)
	}
}

func TestResponseProcessor_PartialRecoveryUsesOnlyDefinedDisplayPaths(t *testing.T) {
	for _, tc := range []struct{ name, raw, want string }{
		{"non-string standalone surface", `{"surface_response":null}`, "Please ask again"},
		{"non-string surface", `{"surface_response":null,"control_packet":{"decision_summary":"actual summary"`, "actual summary"},
		{"nested surface", `{"control_packet":{"surface_response":"decoy","decision_summary":"actual summary"`, "actual summary"},
		{"non-string summary", `{"control_packet":{"decision_summary":["decoy"],"private":"decoy"`, "Please ask again"},
		{"unrelated nested summary", `{"control_packet":{"tool_requests":[{"decision_summary":"decoy"}]`, "Please ask again"},
		{"escaped and case-folded root", "```json\n" + `{"CONTROL_\u0070ACKET":{"DECISION_SUMMARY":"actual summary"`, "actual summary"},
		{"escaped surface", `{"control_packet":{},"SURFACE_\u0072ESPONSE":"actual surface"`, "actual surface"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := NewResponseProcessor().Process(tc.raw)
			if err != nil || !strings.Contains(got.Surface, tc.want) || strings.Contains(got.Surface, "decoy") || strings.Contains(got.Surface, "control_packet") || got.Admission != AdmissionMalformed {
				t.Fatalf("result=%+v, %v, want only defined display text %q", got, err, tc.want)
			}
		})
	}
}

func TestResponseProcessor_PlainFallbackKeepsDisplayValidUTF8(t *testing.T) {
	want := "plain � response"
	got, err := NewResponseProcessor().Process("plain " + string([]byte{0xff}) + " response")
	if err != nil || got.Surface != want || got.Admission != AdmissionPlainOnly {
		t.Fatalf("plain fallback=%+v, %v, want %q", got, err, want)
	}
}
