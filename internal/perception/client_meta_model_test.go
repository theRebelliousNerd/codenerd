package perception

import (
	"context"
	"strings"
	"testing"

	"codenerd/internal/types"
)

func TestMetaClientSendsSelectedModelAndEffort(t *testing.T) {
	for _, tc := range []struct{ model, effort string }{
		{"muse-ember-1.1", "max"},
		{"muse-ember-1.0", "max"},
		{"muse-wonder-1.0", "max"},
		{"muse-spark-1.3", "max"},
		{"muse-spark-1.2", "xhigh"},
		{metaContributorModel, "xhigh"},
		{"muse-future", "max"},
	} {
		t.Run(tc.model, func(t *testing.T) {
			cfg := DefaultOpenAICompatConfig(ProviderMeta, "test-key")
			cfg.Model, cfg.ReasoningEffort = tc.model, tc.effort
			client, err := NewOpenAICompatClient(cfg)
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			if req := client.buildRequest(ctx, nil, false); req.Model != tc.model || req.ReasoningEffort != tc.effort {
				t.Errorf("Chat request = %q/%q, want %q/%q", req.Model, req.ReasoningEffort, tc.model, tc.effort)
			}
			if req := client.newResponsesRequest(ctx, nil); req.Model != tc.model || req.Reasoning == nil || req.Reasoning.Effort != tc.effort {
				t.Errorf("Responses request = %q/%+v, want %q/%q", req.Model, req.Reasoning, tc.model, tc.effort)
			}
		})
	}
}

func TestMetaClientValidatesEffortAgainstEffectiveModel(t *testing.T) {
	cfg := DefaultOpenAICompatConfig(ProviderMeta, "test-key")
	cfg.BaseURL = "http://127.0.0.1:0"
	cfg.Model, cfg.ReasoningEffort = metaContributorModel, "max"
	if _, err := NewOpenAICompatClient(cfg); err == nil || !strings.Contains(err.Error(), "up to xhigh") {
		t.Fatalf("expected constructor to reject Contributor at max, got %v", err)
	}

	cfg.Model = "muse-ember-1.1"
	client, err := NewOpenAICompatClient(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx := types.WithModelName(context.Background(), metaContributorModel)
	if _, err := client.Complete(ctx, "test"); err == nil || !strings.Contains(err.Error(), "up to xhigh") {
		t.Fatalf("expected model override to reject inherited max, got %v", err)
	}
	ctx = types.WithReasoningEffort(ctx, "xhigh")
	if err := client.admit(ctx, "", nil, nil); err != nil {
		t.Fatal(err)
	}
	if got := client.newResponsesRequest(ctx, nil).Model; got != metaContributorModel {
		t.Errorf("Responses override model = %q, want %q", got, metaContributorModel)
	}

	client.SetModel(" muse-wonder-1.0 ")
	if got := client.ModelForContext(context.Background()); got != "muse-wonder-1.0" {
		t.Errorf("SetModel selected %q, want muse-wonder-1.0", got)
	}
}

func TestCompatClient_HasNoDefaultModel(t *testing.T) {
	for _, vendor := range []Provider{ProviderMeta, ProviderDashScope, ProviderMoonshot} {
		if got := DefaultOpenAICompatConfig(vendor, "test-key").Model; got != "" {
			t.Errorf("%s: DefaultOpenAICompatConfig invented the model %q", vendor, got)
		}
	}
}
