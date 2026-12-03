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
		{"mixed duplicate model and answers", `"model":"m0","MODEL":"m1",` + tokens + `,"answers":[]`},
		{"mixed duplicate tokens and answers", `"model":"m0","usage":{"input_tokens":100,"INPUT_TOKENS":10,"output_tokens":0},"answers":[]`},
		{"token aliases", `"usage":{"input_tokens":100,"INPUT_TOKENS":10,"output_tokens":0},` + answers},
		{"answer envelopes without model", tokens + "," + answers + "," + answers},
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

func TestAsk_RecordsIndependentReceiptForRejectedAnswers(t *testing.T) {
	const receipt = `"model":"jev-1.14.0","usage":{"input_tokens":10,"output_tokens":2}`
	for _, tc := range []struct{ name, suffix string }{
		{"duplicate section", `,"answers":{},"ANSWERS":{"study":{"type":"noul","noul":1}}`},
		{"duplicate names", `,"answers":{"study":{"type":"noul","noul":0},"\u0073tudy":{"type":"noul","noul":1}}`},
		{"non-object", `,"answers":[7]`},
		{"missing answers", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				reply(http.StatusOK, "{"+receipt+tc.suffix+"}")(w, r)
			}, nil)
			obs := &incompleteCapture{}
			resp, err := c.Ask(usage.WithObserver(t.Context(), obs), "state", testQuestions())
			if resp != nil || err == nil {
				t.Fatalf("bad answer produced %+v, %v", resp, err)
			}
			if requests.Load() != 1 || obs.unknown != 0 || len(obs.reports) != 1 {
				t.Fatalf("attempts = %d, observer = %+v", requests.Load(), obs)
			}
			got := obs.reports[0]
			if got.Model != "jev-1.14.0" || got.Usage.InputTokens != 10 || got.Usage.OutputTokens != 2 || !got.Usage.Reported() {
				t.Fatalf("incorrect independent usage receipt: %+v", got)
			}
		})
	}
}

func TestAsk_RejectsUnverifiedReceiptForMalformedAnswers(t *testing.T) {
	for _, body := range []string{
		`{"usage":{"input_tokens":10,"output_tokens":0},"answers":[]}`,
		`{"model":"  ","usage":{"input_tokens":10,"output_tokens":0},"answers":[]}`,
		`{"model":"m","usage":{"input_tokens":10},"answers":[]}`,
		`{"model":"m","usage":{"input_tokens":10,"output_tokens":0},"answers":[}`,
	} {
		c, _ := newTestClient(t, reply(http.StatusOK, body), nil)
		obs := &incompleteCapture{}
		resp, err := c.Ask(usage.WithObserver(t.Context(), obs), "state", testQuestions())
		if resp != nil || err == nil || obs.unknown != 1 || len(obs.reports) != 0 {
			t.Errorf("%s: reply = %+v, %v, observer = %+v", body, resp, err, obs)
		}
	}
}

func TestAsk_RetryThenRejectedAnswersKeepsBothAttemptOutcomes(t *testing.T) {
	var requests atomic.Int32
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			reply(http.StatusTooManyRequests, `{"detail":"retry"}`)(w, r)
			return
		}
		reply(http.StatusOK, `{"model":"jev-1.14.0","usage":{"input_tokens":10,"output_tokens":0},"answers":[]}`)(w, r)
	}, nil)
	obs := &incompleteCapture{}
	resp, err := c.Ask(usage.WithObserver(t.Context(), obs), "state", testQuestions())
	if resp != nil || err == nil || requests.Load() != 2 || obs.unknown != 1 || len(obs.reports) != 1 {
		t.Fatalf("reply = %+v, %v, attempts = %d, observer = %+v", resp, err, requests.Load(), obs)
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
