package prompt

import (
	"context"
	"errors"
	"testing"
	"time"

	"codenerd/internal/core/kerneltest"

	"github.com/stretchr/testify/require"
)

func relevanceCacheCompiler(t *testing.T, options ...CompilerOption) *JITPromptCompiler {
	t.Helper()
	identity := NewPromptAtom("identity/core", CategoryIdentity, "You are the agent.")
	identity.IsMandatory = true
	a := NewPromptAtom("flesh/a", CategoryExemplar, "Guidance A")
	b := NewPromptAtom("flesh/b", CategoryExemplar, "Guidance B")
	defaults := []CompilerOption{
		WithEmbeddedCorpus(NewEmbeddedCorpus([]*PromptAtom{identity, a, b})),
		WithKernel(&realKernelQuerier{k: kerneltest.WithWorkspace(t, t.TempDir())}),
		WithVectorSearcher(&queryVectorSearcher{hits: map[string][]SearchResult{
			"first request":  {{AtomID: a.ID, Score: .98}},
			"second request": {{AtomID: b.ID, Score: .98}},
		}}),
	}
	compiler, err := NewJITPromptCompiler(append(defaults, options...)...)
	require.NoError(t, err)
	t.Cleanup(func() { _ = compiler.Close() })
	return compiler
}

type recoveringVectorSearcher struct {
	fixedSearcher
	err error
}

func (s *recoveringVectorSearcher) Search(ctx context.Context, query string, topK int) ([]SearchResult, error) {
	if s.err != nil {
		return nil, s.err
	}
	return s.fixedSearcher.Search(ctx, query, topK)
}

func TestVectorFailureDoesNotCacheAnIncompletePrompt(t *testing.T) {
	search := &recoveringVectorSearcher{fixedSearcher: fixedSearcher{"flesh/a": .98}, err: errors.New("index unavailable")}
	c := relevanceCacheCompiler(t, WithVectorSearcher(search))
	fallback := compileRelevanceRequest(t, c, "first request")
	require.NotContains(t, fallback.Prompt, "Guidance A")
	require.Equal(t, "degraded source: vector search", fallback.Stats.Uncacheable)
	search.err = nil
	healthy := compileRelevanceRequest(t, c, "first request")
	require.False(t, healthy.Stats.CacheHit)
	require.Contains(t, healthy.Prompt, "Guidance A")
	require.True(t, compileRelevanceRequest(t, c, "first request").Stats.CacheHit)
}

func useRelevanceJudge(c *JITPromptCompiler, judge AtomRelevanceJudge) {
	c.SetAtomRelevance(AtomRelevance{Judge: judge, Pool: 1, Timeout: 10 * time.Second, YesPercent: 70, NoPercent: 30})
}

func compileRelevanceRequest(t *testing.T, c *JITPromptCompiler, query string) *CompilationResult {
	t.Helper()
	ctx := relevanceContext().WithTokenBudget(10000, 1000).WithSemanticQuery(query, 1)
	result, err := c.Compile(t.Context(), ctx)
	require.NoError(t, err)
	return result
}

func TestRelevanceCompilerCache_TracksCarryAndCachesStablePrompts(t *testing.T) {
	c := relevanceCacheCompiler(t)
	useRelevanceJudge(c, relevanceJudgeFunc(func(_ context.Context, req AtomRelevanceRequest, atoms []*PromptAtom) (map[string]float64, error) {
		prob := map[string]float64{"flesh/a": .9, "flesh/b": .5}
		if req.Request == "second request" {
			prob = map[string]float64{"flesh/a": .1, "flesh/b": .9}
		}
		out := make(map[string]float64, len(atoms))
		for _, atom := range atoms {
			out[atom.ID] = prob[atom.ID]
		}
		return out, nil
	}))
	first := compileRelevanceRequest(t, c, "first request")
	require.Contains(t, first.Prompt, "Guidance A")
	require.NotContains(t, first.Prompt, "Guidance B")
	require.Equal(t, "flesh carry changed during compile", first.Stats.Uncacheable)
	require.False(t, compileRelevanceRequest(t, c, "first request").Stats.CacheHit)
	require.True(t, compileRelevanceRequest(t, c, "first request").Stats.CacheHit)

	second := compileRelevanceRequest(t, c, "second request")
	require.NotContains(t, second.Prompt, "Guidance A")
	require.Contains(t, second.Prompt, "Guidance B")

	returned := compileRelevanceRequest(t, c, "first request")
	require.False(t, returned.Stats.CacheHit)
	require.Contains(t, returned.Prompt, "Guidance A")
	require.Contains(t, returned.Prompt, "Guidance B", "the intervening request made B available as carry")
	require.False(t, compileRelevanceRequest(t, c, "first request").Stats.CacheHit)
	require.True(t, compileRelevanceRequest(t, c, "first request").Stats.CacheHit)
}

func TestRelevanceCompilerCache_JudgeReplacementDiscardsOldAnswers(t *testing.T) {
	c := relevanceCacheCompiler(t)
	old := &countingJudge{answers: map[string]float64{"flesh/a": .9}}
	useRelevanceJudge(c, old)
	require.Contains(t, compileRelevanceRequest(t, c, "first request").Prompt, "Guidance A")

	replacement := &countingJudge{answers: map[string]float64{"flesh/a": .1}}
	useRelevanceJudge(c, replacement)
	require.NotContains(t, compileRelevanceRequest(t, c, "first request").Prompt, "Guidance A")
	require.Equal(t, 1, replacement.calls, "the previous judge's answer cannot satisfy a replacement configuration")
}

func TestRelevanceCompilerCache_FallbackDoesNotMaskRecovery(t *testing.T) {
	c := relevanceCacheCompiler(t)
	judge := &countingJudge{err: errors.New("judge unavailable"), answers: map[string]float64{"flesh/a": .1}}
	useRelevanceJudge(c, judge)
	fallback := compileRelevanceRequest(t, c, "first request")
	require.Contains(t, fallback.Prompt, "Guidance A", "the vector slot is the ordinary fallback")
	require.Equal(t, "degraded source: atom relevance", fallback.Stats.Uncacheable)

	judge.err = nil
	healthy := compileRelevanceRequest(t, c, "first request")
	require.False(t, healthy.Stats.CacheHit)
	require.NotContains(t, healthy.Prompt, "Guidance A")
	require.Equal(t, 2, judge.calls)
	require.True(t, compileRelevanceRequest(t, c, "first request").Stats.CacheHit)
}
