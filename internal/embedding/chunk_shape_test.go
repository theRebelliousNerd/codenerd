package embedding

import (
	"context"
	"strings"
	"testing"

	"google.golang.org/genai"
)

func TestGenAIRejectsDimensionDriftAcrossChunks(t *testing.T) {
	engine := &GenAIEngine{embed: func(_ context.Context, _ string, contents []*genai.Content, _ *genai.EmbedContentConfig) (*genai.EmbedContentResponse, error) {
		embeddings := make([]*genai.ContentEmbedding, len(contents))
		for i := range embeddings {
			embeddings[i] = &genai.ContentEmbedding{Values: []float32{1}}
			if len(contents) == 1 {
				embeddings[i].Values = []float32{1, 2}
			}
		}
		return &genai.EmbedContentResponse{Embeddings: embeddings}, nil
	}}
	texts := make([]string, maxBatchSize+1)
	for i := range texts {
		texts[i] = "valid"
	}
	if rows, err := engine.EmbedBatch(t.Context(), texts); rows != nil || err == nil || !strings.Contains(err.Error(), "dimensions") {
		t.Fatalf("mixed batch = %v, %v", rows, err)
	}
}

func TestGenAIRejectsNilResponse(t *testing.T) {
	engine := &GenAIEngine{embed: func(context.Context, string, []*genai.Content, *genai.EmbedContentConfig) (*genai.EmbedContentResponse, error) {
		return nil, nil
	}}
	if _, err := engine.Embed(t.Context(), "valid"); err == nil {
		t.Fatal("nil response was accepted")
	}
}
