package embedding

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestResolveInstalledModel_MatchesOnlyTheConfiguredModel(t *testing.T) {
	installed := []string{"embeddinggemma:300m", "nomic-embed-text:latest"}
	// A bare name is its :latest tag, as Ollama resolves it.
	if got := resolveInstalledModel("nomic-embed-text", installed); got != "nomic-embed-text:latest" {
		t.Fatalf("bare name: got %q want nomic-embed-text:latest", got)
	}
	if got := resolveInstalledModel("embeddinggemma:300m", installed); got != "embeddinggemma:300m" {
		t.Fatalf("exact tag: got %q", got)
	}
	// Another tag of the same family is a different model: no match.
	if got := resolveInstalledModel("embeddinggemma", installed); got != "" {
		t.Fatalf("bare name must not resolve to another tag, got %q", got)
	}
	if resolveInstalledModel("missing", installed) != "" {
		t.Fatal("expected empty for missing")
	}
}

func TestIsModelNotFoundStatus(t *testing.T) {
	body := `{"error":"model \"embeddinggemma\" not found, try pulling it first"}`
	if !isModelNotFoundStatus(404, body) {
		t.Fatal("expected 404 not-found body to match")
	}
	if isModelNotFoundStatus(500, "internal") {
		t.Fatal("500 should not match")
	}
}

func TestEnsureModel_BareNameResolvesToLatestOnly(t *testing.T) {
	var pulls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/tags" {
			_ = json.NewEncoder(w).Encode(ollamaTagsResponse{
				Models: []ollamaTagModel{
					{Name: "embeddinggemma:latest"},
					{Name: "nomic-embed-text:latest"},
				},
			})
			return
		}
		if r.URL.Path == "/api/pull" {
			pulls.Add(1)
		}
		http.NotFound(w, r)
	}))
	defer server.Close()

	engine, err := NewOllamaEngine(server.URL, "embeddinggemma", 768)
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.EnsureModel(context.Background()); err != nil {
		t.Fatalf("EnsureModel: %v", err)
	}
	if engine.Model() != "embeddinggemma:latest" {
		t.Fatalf("model = %q want embeddinggemma:latest", engine.Model())
	}
	if pulls.Load() != 0 {
		t.Fatalf("an installed model must not be pulled, got %d pulls", pulls.Load())
	}
}

func TestEnsureModel_NeverSubstitutesAnotherModel(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/tags" {
			_ = json.NewEncoder(w).Encode(ollamaTagsResponse{
				Models: []ollamaTagModel{{Name: "nomic-embed-text:latest"}, {Name: "embeddinggemma:300m"}},
			})
			return
		}
		http.NotFound(w, r) // the pull fails
	}))
	defer server.Close()

	engine, err := NewOllamaEngine(server.URL, "embeddinggemma-2", 768)
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.EnsureModel(context.Background()); err == nil {
		t.Fatal("a missing model whose pull fails must be an error, not a substitute")
	}
	if engine.Model() != "embeddinggemma-2" {
		t.Fatalf("model changed to %q", engine.Model())
	}
}

func TestEnsureModel_AutoPullsWhenMissing(t *testing.T) {
	var pulled atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			// First call empty; after pull, report installed.
			if pulled.Load() == 0 {
				_ = json.NewEncoder(w).Encode(ollamaTagsResponse{Models: nil})
				return
			}
			_ = json.NewEncoder(w).Encode(ollamaTagsResponse{
				Models: []ollamaTagModel{{Name: "embeddinggemma:300m"}},
			})
		case "/api/pull":
			pulled.Add(1)
			var req ollamaPullRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.Name != "embeddinggemma:300m" {
				t.Errorf("pull name = %q", req.Name)
			}
			_ = json.NewEncoder(w).Encode(ollamaPullStatus{Status: "success"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	engine, err := NewOllamaEngine(server.URL, "embeddinggemma:300m", 768)
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.EnsureModel(context.Background()); err != nil {
		t.Fatalf("EnsureModel: %v", err)
	}
	if pulled.Load() != 1 {
		t.Fatalf("expected 1 pull, got %d", pulled.Load())
	}
	if !engine.modelReady {
		t.Fatal("modelReady should be true")
	}
	// Second ensure is a no-op.
	if err := engine.EnsureModel(context.Background()); err != nil {
		t.Fatalf("second EnsureModel: %v", err)
	}
	if pulled.Load() != 1 {
		t.Fatalf("should not pull twice, got %d", pulled.Load())
	}
}

func TestEnsureModel_BootstrapDeadlineDoesNotPoisonLaterPull(t *testing.T) {
	const model = "test-model"
	var pulls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			_ = json.NewEncoder(w).Encode(ollamaTagsResponse{Models: nil})
		case "/api/pull":
			var req ollamaPullRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Name != model || req.Stream {
				t.Errorf("unexpected pull: %+v, decode error: %v", req, err)
				http.Error(w, "unexpected pull", http.StatusBadRequest)
				return
			}
			pulls.Add(1)
			_ = json.NewEncoder(w).Encode(ollamaPullStatus{Status: "success"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	engine, err := NewOllamaEngine(server.URL, model, 768)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	expired, cancelExpired := context.WithDeadline(ctx, time.Now().Add(-time.Second))
	defer cancelExpired()
	if err := engine.EnsureModel(expired); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expired bootstrap EnsureModel = %v, want context.DeadlineExceeded", err)
	}
	if pulls.Load() != 0 || engine.modelReady || engine.pullAttempted {
		t.Fatalf("expired bootstrap left pulls=%d ready=%t attempted=%t", pulls.Load(), engine.modelReady, engine.pullAttempted)
	}

	if err := engine.EnsureModel(ctx); err != nil {
		t.Fatalf("EnsureModel after expired bootstrap: %v", err)
	}
	if !engine.modelReady || engine.Model() != model || pulls.Load() != 1 {
		t.Fatalf("first healthy ensure left ready=%t model=%q pulls=%d, want ready %q after one pull",
			engine.modelReady, engine.Model(), pulls.Load(), model)
	}
	if err := engine.EnsureModel(ctx); err != nil || pulls.Load() != 1 {
		t.Fatalf("ready-model reuse: error=%v pulls=%d, want one total pull", err, pulls.Load())
	}
}

func TestEnsureModel_BootstrapCancellationDoesNotPoisonLaterPull(t *testing.T) {
	const model = "test-model"
	var pullCalls atomic.Int32
	started, stopped := make(chan struct{}), make(chan struct{})
	ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			_ = json.NewEncoder(w).Encode(ollamaTagsResponse{Models: nil})
		case "/api/pull":
			var req ollamaPullRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Name != model || req.Stream {
				t.Errorf("unexpected pull: %+v, decode error: %v", req, err)
				http.Error(w, "unexpected pull", http.StatusBadRequest)
				return
			}
			if pullCalls.Add(1) == 1 {
				close(started)
				select {
				case <-r.Context().Done():
					close(stopped)
				case <-ctx.Done():
					t.Error("server did not observe bootstrap cancellation")
				}
				return
			}
			_ = json.NewEncoder(w).Encode(ollamaPullStatus{Status: "success"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	engine, err := NewOllamaEngine(server.URL, model, 768)
	if err != nil {
		t.Fatal(err)
	}
	bootstrapCtx, cancelBootstrap := context.WithCancel(ctx)
	defer cancelBootstrap()
	result := make(chan error, 1)
	go func() { result <- engine.EnsureModel(bootstrapCtx) }()
	select {
	case <-started:
	case err := <-result:
		t.Fatalf("bootstrap returned before its pull entered: %v", err)
	case <-ctx.Done():
		t.Fatal("bootstrap pull did not enter")
	}
	cancelBootstrap()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("bootstrap EnsureModel = %v, want context.Canceled", err)
		}
	case <-ctx.Done():
		t.Fatal("bootstrap EnsureModel did not return after cancellation")
	}
	select {
	case <-stopped:
	case <-ctx.Done():
		t.Fatal("bootstrap pull handler did not observe cancellation")
	}
	if engine.modelReady || engine.pullAttempted {
		t.Fatalf("canceled pull left ready=%t attempted=%t", engine.modelReady, engine.pullAttempted)
	}

	if err := engine.EnsureModel(ctx); err != nil {
		t.Fatalf("EnsureModel retry: %v", err)
	}
	if !engine.modelReady || engine.Model() != model || pullCalls.Load() != 2 {
		t.Fatalf("retry left ready=%t model=%q pulls=%d, want ready %q after exactly two pulls",
			engine.modelReady, engine.Model(), pullCalls.Load(), model)
	}
	if err := engine.EnsureModel(ctx); err != nil || pullCalls.Load() != 2 {
		t.Fatalf("ready-model reuse: error=%v pulls=%d, want two total pulls", err, pullCalls.Load())
	}
}

func TestEnsureModel_TruncatedPullDoesNotMarkReady(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			_ = json.NewEncoder(w).Encode(ollamaTagsResponse{Models: nil})
		case "/api/pull":
			// Send HTTP 200 and a partial body that cannot witness a
			// completed download.
			w.Header().Set("Content-Length", "100")
			_, _ = io.WriteString(w, `{"status":"succ`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	engine, err := NewOllamaEngine(server.URL, "test-model", 768)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := engine.EnsureModel(ctx); !errors.Is(err, io.ErrUnexpectedEOF) || engine.modelReady {
		t.Fatalf("truncated pull left error=%v ready=%t, want unexpected EOF and unavailable model", err, engine.modelReady)
	}
}

func TestEmbed_AutoPullsOn404(t *testing.T) {
	var embCalls, pullCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			if pullCalls.Load() == 0 {
				_ = json.NewEncoder(w).Encode(ollamaTagsResponse{Models: nil})
			} else {
				_ = json.NewEncoder(w).Encode(ollamaTagsResponse{
					Models: []ollamaTagModel{{Name: "embeddinggemma:300m"}},
				})
			}
		case "/api/pull":
			pullCalls.Add(1)
			_ = json.NewEncoder(w).Encode(ollamaPullStatus{Status: "success"})
		case "/api/embeddings":
			n := embCalls.Add(1)
			if n == 1 {
				// Simulate missing model on first embed (EnsureModel may have
				// already pulled; force a not-found path by failing first).
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":"model \"embeddinggemma:300m\" not found, try pulling it first"}`))
				return
			}
			_ = json.NewEncoder(w).Encode(ollamaEmbedResponse{Embedding: []float32{0.1, 0.2, 0.3}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	engine, err := NewOllamaEngine(server.URL, "embeddinggemma:300m", 3)
	if err != nil {
		t.Fatal(err)
	}
	// Skip preflight ready so first embed hits 404 path cleanly.
	engine.modelReady = true

	emb, err := engine.Embed(context.Background(), "hello")
	if err != nil {
		t.Fatalf("Embed after auto-pull: %v", err)
	}
	if len(emb) != 3 {
		t.Fatalf("dims=%d", len(emb))
	}
	if pullCalls.Load() < 1 {
		t.Fatalf("expected pull on 404, got %d", pullCalls.Load())
	}
}
