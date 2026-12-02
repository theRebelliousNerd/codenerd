package embedding

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync/atomic"
	"unicode/utf8"
)

// InputTooLongError is a text longer than the model's input window. The same
// text fails the same way every time, so it is never retried as is.
type InputTooLongError struct {
	Chars int
	Model string
}

func (e *InputTooLongError) Error() string {
	return fmt.Sprintf("embedding input of %d characters exceeds the context length of model %q", e.Chars, e.Model)
}

// inputCeiling is what an engine has learned about its model's input window:
// the length of the shortest text the model refused. Texts at least that long
// are split before they are sent, so a known-too-long request is never paid
// for twice. Zero means nothing has been refused yet.
type inputCeiling struct{ refused atomic.Int64 }

func (c *inputCeiling) note(chars int) {
	for {
		cur := c.refused.Load()
		if cur != 0 && cur <= int64(chars) {
			return
		}
		if c.refused.CompareAndSwap(cur, int64(chars)) {
			return
		}
	}
}

func (c *inputCeiling) tooLong(chars int) bool {
	cur := c.refused.Load()
	return cur != 0 && int64(chars) >= cur
}

// minSplitChars stops the split when a piece this short is still refused: the
// model's window is then not the problem, and splitting further would only
// multiply the failure.
const minSplitChars = 64

// embedLong embeds text of any length with a model whose window is smaller.
// A text the model refuses is split at the most natural boundary near its
// middle (paragraph, then line, sentence, clause, word, then character) and
// each half is embedded the same way. The halves combine into one vector: the
// mean of their vectors weighted by length, normalized, which is what a single
// embedding of the whole text approximates. The learned ceiling splits a text
// up front once a shorter one has been refused.
func embedLong(ctx context.Context, text string, ceiling *inputCeiling, once func(context.Context, string) ([]float32, error)) ([]float32, error) {
	var pooled vectorPool
	// Keep the provider's original vector for input that fits in one call.
	vec, err := embedPieces(ctx, text, ceiling, once, nil)
	if err != nil || vec != nil {
		return vec, err
	}
	left, right := splitForEmbedding(text)
	for _, piece := range []string{left, right} {
		if _, err := embedPieces(ctx, piece, ceiling, once, &pooled); err != nil {
			return nil, err
		}
	}
	return pooled.normalized(), nil
}

// A nil pool means the caller wants the original vector or a split signal.
func embedPieces(ctx context.Context, text string, ceiling *inputCeiling, once func(context.Context, string) ([]float32, error), pool *vectorPool) ([]float32, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	chars := utf8.RuneCountInString(text)
	small := chars < 2*minSplitChars
	if small || !ceiling.tooLong(chars) {
		vec, err := once(ctx, text)
		if err == nil {
			if pool == nil {
				return vec, nil
			}
			return nil, pool.add(vec, chars)
		}
		var tooLong *InputTooLongError
		if !errors.As(err, &tooLong) {
			return nil, err
		}
		ceiling.note(chars)
		if small {
			return nil, fmt.Errorf("%w, and so is a %d-character piece of it: splitting cannot help, configure a model with a longer context", err, chars)
		}
	}
	if pool == nil {
		return nil, nil
	}
	left, right := splitForEmbedding(text)
	if _, err := embedPieces(ctx, left, ceiling, once, pool); err != nil {
		return nil, err
	}
	return embedPieces(ctx, right, ceiling, once, pool)
}

// splitBoundaries are tried in order; the first one found inside the middle
// half of the text wins, so a piece keeps whole paragraphs, lines or
// sentences whenever the text has them.
var splitBoundaries = []string{"\n\n", "\n", ". ", "? ", "! ", "; ", ", ", " "}

// splitForEmbedding cuts text in two near its middle at the strongest
// boundary available there. Both pieces are non-empty.
func splitForEmbedding(text string) (string, string) {
	runes := []rune(text)
	n := len(runes)
	mid := n / 2
	lo, hi := n/4, n-n/4
	for _, sep := range splitBoundaries {
		sepRunes := []rune(sep)
		best := -1
		for i := lo; i+len(sepRunes) <= hi; i++ {
			if !slices.Equal(runes[i:i+len(sepRunes)], sepRunes) {
				continue
			}
			cut := i + len(sepRunes)
			if best < 0 || absInt(cut-mid) < absInt(best-mid) {
				best = cut
			}
		}
		if best > 0 && best < n {
			left, right := strings.TrimSpace(string(runes[:best])), strings.TrimSpace(string(runes[best:]))
			if left != "" && right != "" {
				return left, right
			}
		}
	}
	return string(runes[:mid]), string(runes[mid:])
}

type vectorPool struct{ sum []float64 }

func (p *vectorPool) add(vector []float32, weight int) error {
	if p.sum == nil {
		p.sum = make([]float64, len(vector))
	}
	if len(vector) != len(p.sum) {
		return fmt.Errorf("pooling embeddings of different lengths %d and %d", len(p.sum), len(vector))
	}
	for i, value := range vector {
		p.sum[i] += float64(value) * float64(weight)
	}
	return nil
}

func (p *vectorPool) normalized() []float32 {
	var squared float64
	for _, value := range p.sum {
		squared += value * value
	}
	out := make([]float32, len(p.sum))
	if squared != 0 {
		scale := 1 / math.Sqrt(squared)
		for i, value := range p.sum {
			out[i] = float32(value * scale)
		}
	}
	return out
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
