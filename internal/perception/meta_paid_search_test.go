package perception

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"codenerd/internal/broker"
	"codenerd/internal/config"
)

func TestMetaDisablePaidWebSearchAllRoles(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			t.Errorf("unexpected transport path %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"ready"},"finish_reason":"stop"}]}`)
	}))
	defer server.Close()

	path := filepath.Join(t.TempDir(), "config.json")
	raw := fmt.Sprintf(`{"provider":"meta","meta_api_key":"unit-test","model":"muse-ember-1.1","base_url":%q,
        "meta":{"enable_web_search":true,"disable_paid_web_search":true},
        "classification_model":"muse-ember-1.1","worker":{"provider":"meta","model":"muse-ember-1.1"},
        "planner":{"provider":"meta","model":"muse-ember-1.1"}}`, server.URL)
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadUserConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	pc, err := ProviderConfigFromUserConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	routes := map[string]func() (LLMClient, error){
		"main":       func() (LLMClient, error) { return NewClientFromConfig(pc) },
		"classifier": func() (LLMClient, error) { return NewClassificationClientFromConfig(pc) },
		"worker":     func() (LLMClient, error) { return NewWorkerClientFromUserConfig(cfg) },
		"planner":    func() (LLMClient, error) { return NewPlannerClientFromUserConfig(cfg) },
		"routed": func() (LLMClient, error) {
			return NewRoutedClientFromUserConfig(cfg, cfg.GetWorkerLLMConfig(), "meta", "muse-ember-1.1")
		},
	}
	for role, build := range routes {
		t.Run(role, func(t *testing.T) {
			client, err := build()
			if err != nil {
				t.Fatal(err)
			}
			meta, ok := broker.Base(client).(*OpenAICompatClient)
			if !ok {
				t.Fatalf("unexpected client %T", client)
			}
			before := requests.Load()
			meta.SetEnableWebSearch(true)
			if meta.IsWebSearchEnabled() || meta.SupportsGrounding() || meta.SupportsGroundedWebSearch() {
				t.Fatal("paid search advertised after opt-out")
			}
			if _, err := meta.GroundedWebSearch(context.Background(), "research this"); err == nil || !strings.Contains(err.Error(), "disable_paid_web_search") {
				t.Fatalf("explicit search returned %v", err)
			}
			if requests.Load() != before {
				t.Fatal("blocked search reached transport")
			}
			text, err := client.Complete(context.Background(), "ready?")
			if err != nil || text != "ready" || requests.Load() != before+1 {
				t.Fatalf("ordinary inference text=%q err=%v requests=%d", text, err, requests.Load()-before)
			}
		})
	}
}
