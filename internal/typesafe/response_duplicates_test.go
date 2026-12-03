package typesafe

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"codenerd/internal/usage"
)

func TestAsk_RejectsAmbiguousEnvelopeMembers(t *testing.T) {
	const tokens = `"usage":{"input_tokens":10,"output_tokens":0}`
	const answers = `"answers":{"study":{"type":"noul","noul":0.5}}`
	for _, tc := range []struct{ name, body string }{
		{"model aliases", `"model":"m0","MODEL":"m1",` + tokens + "," + answers},
		{"usage envelopes", `"usage":{"input_tokens":100,"output_tokens":0},` + tokens + "," + answers},
		{"token aliases", `"usage":{"input_tokens":100,"INPUT_TOKENS":10,"output_tokens":0},` + answers},
		{"answer envelopes", tokens + "," + answers + "," + answers},
		{"escaped question names", tokens + `,"answers":{"study":{"type":"noul","noul":0},"\u0073tudy":{"type":"noul","noul":1}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				reply(http.StatusOK, "{"+tc.body+"}")(w, r)
			}, nil)
			obs := &incompleteCapture{}
			resp, err := c.Ask(usage.WithObserver(t.Context(), obs), "state", testQuestions())
			if resp != nil || err == nil || !strings.Contains(err.Error(), "duplicate JSON member") {
				t.Fatalf("ambiguous envelope produced %+v, %v", resp, err)
			}
			if requests.Load() != 1 || obs.unknown != 1 || len(obs.reports) != 0 {
				t.Fatalf("attempts = %d, observer = %+v", requests.Load(), obs)
			}
		})
	}
}

func TestAsk_RejectsAmbiguousAnswerMembersButKeepsUsage(t *testing.T) {
	body := `{"model":"m","usage":{"input_tokens":10,"output_tokens":0,"trace":{"x":0,"x":1}},"metadata":0,"metadata":1,"answers":{
		"choice":{"type":"choice","choice":"unoffered","CHOICE":"a","confidence":0.7,"probabilities":{"a":1}},
		"choice_probs":{"type":"choice","choice":"a","confidence":0.7,"probabilities":{"a":0,"\u0061":1}},
		"score":{"type":"score","score":0,"SCORE":1,"confidence":0.7,"legend":{"0":"a","1":"b"},"probabilities":{"0":0,"1":1}},
		"legend":{"type":"score","score":1,"confidence":0.7,"legend":{"0":"first","0":"a","1":"b"},"probabilities":{"0":0,"1":1}},
		"tag":{"type":"score","TYPE":"noul","noul":0.5},
		"ok":{"type":"choice","choice":"a","confidence":0.7,"probabilities":{"a":0.5,"A":0.5},"extra":0,"extra":{"choice":"ignore","choice":"ignore again"}}
	}}`
	c, _ := newTestClient(t, reply(http.StatusOK, body), nil)
	obs := &incompleteCapture{}
	resp, err := c.Ask(usage.WithObserver(t.Context(), obs), "state", map[string]Question{
		"choice": Choice{Instructions: "choose", Criteria: map[string]any{"a": nil}},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"choice", "choice_probs"} {
		if _, err := resp.Choice(name); err == nil || !strings.Contains(err.Error(), "duplicate JSON member") {
			t.Errorf("choice %q: %v", name, err)
		}
	}
	for _, name := range []string{"score", "legend"} {
		if _, err := resp.Score(name); err == nil || !strings.Contains(err.Error(), "duplicate JSON member") {
			t.Errorf("score %q: %v", name, err)
		}
	}
	if _, err := resp.Noul("tag"); err == nil || !strings.Contains(err.Error(), "duplicate JSON member") {
		t.Errorf("duplicate type tag: %v", err)
	}
	if ok, err := resp.Choice("ok"); err != nil || len(ok.Probabilities) != 2 || ok.Choice != "a" {
		t.Fatalf("unknown metadata or case-distinct option labels changed healthy answer: %+v, %v", ok, err)
	}
	if obs.unknown != 0 || len(obs.reports) != 1 || obs.reports[0].Usage.InputTokens != 10 {
		t.Fatalf("answer-only ambiguity changed billing: %+v", obs)
	}
}
