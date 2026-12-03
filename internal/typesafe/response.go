package typesafe

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
)

// Usage is the billable size of one request. Input tokens are the cost; output
// tokens are currently free.
type Usage struct {
	InputTokens  int `json:"input_tokens"`
	OutputTokens int `json:"output_tokens"`
}

// Response is the reply to Ask. Model is the versioned ID that answered, which
// differs from the configured alias once the alias moves; record it beside any
// threshold tuned against an answer.
type Response struct {
	Model   string
	Usage   Usage
	answers map[string]json.RawMessage
}

// rejectedAnswerReceipt carries independently validated billing data on a
// successful HTTP attempt whose answer section could not be admitted.
type rejectedAnswerReceipt struct {
	cause   error
	receipt Response
}

func (e *rejectedAnswerReceipt) Error() string { return e.cause.Error() }
func (e *rejectedAnswerReceipt) Unwrap() error { return e.cause }

func responseReceipt(err error) *Response {
	var rejected *rejectedAnswerReceipt
	if errors.As(err, &rejected) {
		return &rejected.receipt
	}
	return nil
}

func (r *Response) UnmarshalJSON(b []byte) error {
	if err := checkUniqueMembers(b, []string{"model", "usage"}, map[string][]string{
		"usage": {"input_tokens", "output_tokens"},
	}); err != nil {
		return err
	}
	var wire struct {
		Model   string          `json:"model"`
		Answers json.RawMessage `json:"answers"`
		Usage   struct {
			InputTokens  *int `json:"input_tokens"`
			OutputTokens *int `json:"output_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(b, &wire); err != nil {
		return err
	}
	in, out := wire.Usage.InputTokens, wire.Usage.OutputTokens
	if in == nil || out == nil || *in < 0 || *out < 0 || *in > math.MaxInt-*out {
		return fmt.Errorf("reply lacks valid input and output usage")
	}
	decoded := Response{Model: wire.Model, Usage: Usage{InputTokens: *in, OutputTokens: *out}}
	reject := func(err error) error {
		// A rejected reply must identify the model on the wire for its
		// billing to be independently attributable.
		if strings.TrimSpace(decoded.Model) == "" {
			return err
		}
		return &rejectedAnswerReceipt{cause: err, receipt: decoded}
	}
	if err := checkUniqueMembers(b, []string{"answers"}, map[string][]string{"answers": nil}); err != nil {
		return reject(err)
	}
	if len(wire.Answers) != 0 {
		if err := json.Unmarshal(wire.Answers, &decoded.answers); err != nil {
			return reject(err)
		}
	}
	if len(decoded.answers) == 0 {
		return reject(fmt.Errorf("reply lacks answers"))
	}
	*r = decoded
	return nil
}

// ChoiceAnswer is the winning option with the whole distribution. Confidence
// is how concentrated the distribution is, not how likely the choice is to be
// right; read Probabilities for that.
type ChoiceAnswer struct {
	Choice        string
	Confidence    float64
	Probabilities map[string]float64
}

// ScoreAnswer is the probability-weighted level, which may fall between
// integers. Probabilities and Legend share their keys (the level numbers);
// look at the distribution before trusting a middle score.
type ScoreAnswer struct {
	Score         float64
	Confidence    float64
	Legend        map[string]any
	Probabilities map[string]float64
}

// Names lists the answered question names, sorted.
func (r *Response) Names() []string {
	names := make([]string, 0, len(r.answers))
	for n := range r.answers {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// answer decodes the named answer into out after checking its type tag.
func (r *Response) answer(name, want string, out any) error {
	raw, ok := r.answers[name]
	if !ok {
		return fmt.Errorf("typesafe: no answer named %q (answered: %v)", name, r.Names())
	}
	var fields []string
	var nested map[string][]string
	switch want {
	case "noul":
		fields = []string{"type", "noul"}
	case "choice":
		fields = []string{"type", "choice", "confidence", "probabilities"}
		nested = map[string][]string{"probabilities": nil}
	case "score":
		fields = []string{"type", "score", "confidence", "legend", "probabilities"}
		nested = map[string][]string{"legend": nil, "probabilities": nil}
	}
	if err := checkUniqueMembers(raw, fields, nested); err != nil {
		return fmt.Errorf("typesafe: answer %q is malformed: %w", name, err)
	}
	var tag struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(raw, &tag); err != nil {
		return fmt.Errorf("typesafe: answer %q is malformed: %w", name, err)
	}
	if tag.Type != want {
		return fmt.Errorf("typesafe: answer %q is type %q, not %q", name, tag.Type, want)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("typesafe: answer %q is malformed: %w", name, err)
	}
	return nil
}

// Noul returns the probability, from 0 to 1, that the statement is true.
func (r *Response) Noul(name string) (float64, error) {
	var a struct {
		Noul *float64 `json:"noul"`
	}
	if err := r.answer(name, "noul", &a); err != nil {
		return 0, err
	}
	if !isProbability(a.Noul) {
		return 0, fmt.Errorf("typesafe: answer %q has no probability in [0,1]", name)
	}
	return *a.Noul, nil
}

// Choice returns the selected option and its distribution.
func (r *Response) Choice(name string) (ChoiceAnswer, error) {
	var a struct {
		Choice        string              `json:"choice"`
		Confidence    *float64            `json:"confidence"`
		Probabilities map[string]*float64 `json:"probabilities"`
	}
	if err := r.answer(name, "choice", &a); err != nil {
		return ChoiceAnswer{}, err
	}
	probs, valid := validDistribution(a.Probabilities)
	if !valid || !isProbability(a.Confidence) || a.Choice == "" || a.Probabilities[a.Choice] == nil {
		return ChoiceAnswer{}, fmt.Errorf("typesafe: answer %q has invalid choice, confidence or probabilities", name)
	}
	return ChoiceAnswer{Choice: a.Choice, Confidence: *a.Confidence, Probabilities: probs}, nil
}

// Score returns the expected score and the level distribution.
func (r *Response) Score(name string) (ScoreAnswer, error) {
	var a struct {
		Score         *float64            `json:"score"`
		Confidence    *float64            `json:"confidence"`
		Legend        map[string]any      `json:"legend"`
		Probabilities map[string]*float64 `json:"probabilities"`
	}
	if err := r.answer(name, "score", &a); err != nil {
		return ScoreAnswer{}, err
	}
	probs, valid := validDistribution(a.Probabilities)
	if !valid || !isProbability(a.Confidence) || a.Score == nil ||
		len(a.Legend) != len(probs) || len(probs) > maxScoreLevels ||
		*a.Score < 0 || *a.Score > float64(len(probs)-1) {
		return ScoreAnswer{}, fmt.Errorf("typesafe: answer %q has invalid score, confidence, legend or probabilities", name)
	}
	for i := range len(probs) {
		key := strconv.Itoa(i)
		if _, ok := probs[key]; !ok || a.Legend[key] == nil {
			return ScoreAnswer{}, fmt.Errorf("typesafe: answer %q lacks score level %s", name, key)
		}
	}
	return ScoreAnswer{Score: *a.Score, Confidence: *a.Confidence, Legend: a.Legend, Probabilities: probs}, nil
}

func isProbability(p *float64) bool {
	return p != nil && *p >= 0 && *p <= 1
}

func validDistribution(wire map[string]*float64) (map[string]float64, bool) {
	if len(wire) == 0 {
		return nil, false
	}
	probs := make(map[string]float64, len(wire))
	for key, p := range wire {
		if !isProbability(p) {
			return nil, false
		}
		probs[key] = *p
	}
	return probs, true
}
