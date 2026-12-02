package chat

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"codenerd/internal/config"
	"codenerd/internal/learnjudge"
	"codenerd/internal/perception"
	"codenerd/internal/typesafe"
)

// jev_correction_test.go: a turn is learned from only when the kernel derives
// learning_correction (jev_correction.go, policy/jev_learning.mg), and the
// turn itself still runs (learning_auto.go). Jev's judgment outranks the rebuke-phrase reading;
// a turn Jev did not judge falls back to it.

// correctionJev answers corrects_last_turn with p and every other noul 0.5,
// and records which questions it was asked. fail makes every call a 500.
type correctionJev struct {
	mu    sync.Mutex
	p     float64
	fail  bool
	asked map[string]int
}

func (f *correctionJev) attach(t *testing.T, m Model, sec config.TypeSafeConfig) Model {
	t.Helper()
	f.asked = map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		var req struct {
			Questions map[string]json.RawMessage `json:"questions"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode: %v", err)
		}
		for name := range req.Questions {
			f.asked[name]++
		}
		if f.fail {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		answers := map[string]any{}
		for name := range req.Questions {
			p := 0.5
			if name == learnjudge.CorrectsLastTurn {
				p = f.p
			}
			answers[name] = map[string]any{"type": "noul", "noul": p}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"model": "jev-fake", "answers": answers, "usage": map[string]any{"input_tokens": 100, "output_tokens": 1}})
	}))
	t.Cleanup(srv.Close)
	c, err := typesafe.NewClient(typesafe.Options{Model: "jev-fake", BaseURL: srv.URL, APIKey: "k", Retry: &typesafe.RetryPolicy{}})
	if err != nil {
		t.Fatal(err)
	}
	m.jev = c
	sec.Model, sec.BaseURL, sec.APIKey = "jev-fake", srv.URL, "k"
	m.Config.TypeSafe = &sec
	return m
}

func (f *correctionJev) timesAsked() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.asked[learnjudge.CorrectsLastTurn]
}

// correctionModel is a chat with one finished exchange and the new message in
// history, as handleSubmit leaves it.
func correctionModel(t *testing.T, input string) Model {
	t.Helper()
	m, _ := journeyModel(t, config.WorkModeYolo, perception.Intent{
		Category: "/query", Verb: "/converse", Target: "none", Confidence: 0.9, Response: "Understood.",
	})
	now := time.Now()
	m.history = []Message{
		{Role: "user", Content: "make Max return 0 for an empty slice", Time: now},
		{Role: "assistant", Content: "Done: Min in stats.go now returns 0 for an empty slice.", Time: now},
		{Role: "user", Content: input, Time: now},
	}
	return m
}

// correctionSource runs the turn and returns the kernel's correction
// decision. The turn's own reply is never replaced by the learning loop.
func correctionSource(t *testing.T, m Model, input string) (string, bool) {
	t.Helper()
	m.statusChan = make(chan string, 64)
	msg := awaitProcessStream(t, m.processInput(input, 0)())
	if _, ok := msg.(errorMsg); ok {
		t.Fatalf("the turn failed: %v", msg)
	}
	source, corrected := m.learningCorrection()
	if corrected {
		// Learning deliberately outlives the reply. Join it before t.Cleanup
		// closes the fake provider, including when a rebuke bypasses Jev's
		// correction classifier but still uses Jev for the learned mapping.
		timeout := time.NewTimer(10 * time.Second)
		defer timeout.Stop()
		for {
			select {
			case status := <-m.statusChan:
				if strings.HasPrefix(status, "Learning: ") {
					return source, true
				}
			case <-timeout.C:
				t.Fatal("background correction learning did not finish")
			}
		}
	}
	return source, false
}

func TestCorrection_TruthTable(t *testing.T) {
	t.Parallel()
	failing := func() *correctionJev { return &correctionJev{fail: true} }
	cases := []struct {
		name    string
		input   string
		jev     *correctionJev
		sec     config.TypeSafeConfig
		noJev   bool
		want    string // "" means the turn routes as usual
		askedOK bool
	}{
		{name: "jev reads a correction", input: "no, I said Max, not Min", jev: &correctionJev{p: 0.93}, want: "jev", askedOK: true},
		{name: "jev correction without any rebuke word", input: "that's the other function", jev: &correctionJev{p: 0.88}, want: "jev", askedOK: true},
		{name: "a bare stop is not a correction", input: "stop", jev: &correctionJev{p: 0.04}, askedOK: true},
		{name: "jev no outranks the rebuke phrase", input: "wrong", jev: &correctionJev{p: 0.12}, askedOK: true},
		{name: "unsettled acts on nothing", input: "you made a mistake", jev: &correctionJev{p: 0.5}, askedOK: true},
		{name: "jev failing falls back to the rebuke phrase", input: "that's wrong", jev: failing(), want: "rebuke_phrase", askedOK: true},
		{name: "jev failing and no rebuke phrase", input: "stop", jev: failing(), askedOK: true},
		{name: "switch off falls back to the rebuke phrase", input: "wrong", jev: &correctionJev{p: 0.01}, sec: config.TypeSafeConfig{CorrectionJudgments: boolPtr(false)}, want: "rebuke_phrase"},
		{name: "no jev configured falls back to the rebuke phrase", input: "bad bot", noJev: true, want: "rebuke_phrase"},
		{name: "no jev and a task that mentions a failure", input: "Mean in stats.go is wrong - go test says TestMean fails and it returns 6 instead of 4", noJev: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := correctionModel(t, tc.input)
			if !tc.noJev {
				m = tc.jev.attach(t, m, tc.sec)
			}
			source, ok := correctionSource(t, m, tc.input)
			if tc.want == "" && ok {
				t.Fatalf("turn was read as a correction (source %s), want no learning", source)
			}
			if tc.want != "" && (!ok || source != tc.want) {
				t.Fatalf("learning_correction = %q (%v), want %q", source, ok, tc.want)
			}
			if !tc.noJev {
				if asked := tc.jev.timesAsked() > 0; asked != tc.askedOK {
					t.Fatalf("correction question asked = %v, want %v", asked, tc.askedOK)
				}
			}
		})
	}
}

// A first message has no reply to correct: nothing is asked.
func TestCorrection_FirstTurnAsksNothing(t *testing.T) {
	t.Parallel()
	m, _ := journeyModel(t, config.WorkModeYolo, perception.Intent{Category: "/query", Verb: "/converse", Target: "none", Confidence: 0.9, Response: "Hi."})
	m.history = []Message{{Role: "user", Content: "wrong", Time: time.Now()}}
	jev := &correctionJev{p: 0.99}
	m = jev.attach(t, m, config.TypeSafeConfig{})
	source, ok := correctionSource(t, m, "wrong")
	if ok {
		t.Fatalf("a first message became a correction (%s)", source)
	}
	if jev.timesAsked() != 0 {
		t.Fatal("asked about a reply that does not exist")
	}
}

func TestLastExchange(t *testing.T) {
	h := []Message{
		{Role: "user", Content: "first"},
		{Role: "assistant", Content: "reply one"},
		{Role: "user", Content: "second"},
		{Role: "assistant", Content: "reply two"},
		{Role: "user", Content: "no, the other one"},
	}
	got := lastExchange(h, "no, the other one")
	if got.PreviousRequest != "second" || got.LastReply != "reply two" || got.Message != "no, the other one" {
		t.Fatalf("lastExchange = %+v", got)
	}
	if got := lastExchange(h[:1], "first"); got.LastReply != "" {
		t.Fatalf("no reply yet, got %+v", got)
	}
}

func boolPtr(b bool) *bool { return &b }

// The chosen option's command decides a learning confirmation: the No option's
// label also contains "learn this", which reads as a yes.
func TestLearningConfirmationAnswer(t *testing.T) {
	cases := []struct {
		in      string
		yes, no bool
	}{
		{"No, do not learn this (/learn_no)", false, true},
		{"Yes, learn this mapping (/learn_yes)", true, false},
		{"yes", true, false},
		{"no", false, true},
		{"learn this but do not keep it", false, true},
		{"hmm", false, true},
	}
	for _, tc := range cases {
		if yes, no := learningConfirmationAnswer(tc.in); yes != tc.yes || no != tc.no {
			t.Errorf("learningConfirmationAnswer(%q) = %v,%v, want %v,%v", tc.in, yes, no, tc.yes, tc.no)
		}
	}
}
