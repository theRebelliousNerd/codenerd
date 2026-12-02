package system

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"codenerd/internal/config"
	"codenerd/internal/store"
	"codenerd/internal/world"
)

// One boot per test: this boots exactly once.
func TestBootRefreshesWorldModel(t *testing.T) {
	workspace := t.TempDir()
	os.MkdirAll(filepath.Join(workspace, ".nerd"), 0755)
	os.WriteFile(filepath.Join(workspace, "hello.go"), []byte("package main\n\nfunc main() {}\n"), 0644)

	mockKernel := &MockSystemKernel{}
	mockLLM := &MockLLMClient{}
	mockUserConfig := config.DefaultUserConfig()
	mockUserConfig.Embedding = &config.EmbeddingConfig{Provider: "none"}

	cortex, err := BootCortexWithConfig(context.Background(), BootConfig{
		Workspace: workspace,
		APIKey:    "test-key",
		DisableSystemShards: []string{
			"constitution_gate",
			"perception_firewall",
			"executive_policy",
			"session_planner",
			"tactile_router",
			"campaign_runner",
			"mangle_repair",
			"legislator",
		},
		UserConfigOverride: mockUserConfig,
		LLMClientOverride:  mockLLM,
		KernelOverride:     mockKernel,
	})
	if err != nil {
		t.Fatalf("BootCortexWithConfig failed: %v", err)
	}
	defer cortex.Close()

	assertBootTopology(t, cortex)
}

func assertBootTopology(t *testing.T, cortex *Cortex) {
	t.Helper()
	facts, err := cortex.Kernel.Query("file_topology")
	if err != nil {
		t.Fatalf("Query file_topology: %v", err)
	}
	for _, f := range facts {
		if len(f.Args) == 0 {
			continue
		}
		if s, ok := f.Args[0].(string); ok && s == "hello.go" {
			return
		}
	}
	t.Fatalf("canonical hello.go missing in %v", facts)
}

type worldBootKernelWitness struct {
	MockSystemKernel
	loadedLegacyScan bool
}

func (k *worldBootKernelWitness) LoadFactsFromFile(string) error {
	k.loadedLegacyScan = true
	return nil
}

func TestBootRebuildsCorruptWorldGenerationDespiteUnchangedManifest(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	nerd := filepath.Join(root, ".nerd")
	mangleDir := filepath.Join(nerd, "mangle")
	if err := os.MkdirAll(mangleDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "hello.go"), []byte("package main\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mangleDir, "scan.mg"), []byte("stale().\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	db, err := store.NewLocalStore(filepath.Join(nerd, "knowledge.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	scanner := world.NewScanner()
	opts := world.IncrementalOptions{SkipWhenUnchanged: true}
	if _, err := scanner.ScanWorkspaceIncremental(ctx, root, db, opts); err != nil {
		t.Fatal(err)
	}
	if unchanged, err := scanner.ScanWorkspaceIncremental(ctx, root, db, opts); err != nil || unchanged == nil || !unchanged.Unchanged {
		t.Fatalf("fixture manifest is not unchanged: %+v, %v", unchanged, err)
	}
	if _, err := db.GetDB().Exec(`INSERT INTO world_facts(path,depth,fingerprint,predicate,args)
		VALUES ('removed.go','fast','rev','corrupt',X'FF')`); err != nil {
		t.Fatal(err)
	}
	kernel := &worldBootKernelWitness{}
	bctx := &bootContext{
		ctx: ctx, workspace: root, appCfg: config.DefaultUserConfig(),
		cfg: BootConfig{KernelOverride: kernel}, localDB: db, scanner: scanner,
	}
	if err := initKernel(bctx); err != nil {
		t.Fatal(err)
	}
	if !bctx.rebuildWorldCache || kernel.loadedLegacyScan {
		t.Fatalf("corrupt warm cache admitted legacy fallback or missed rebuild: %+v", kernel)
	}
	refreshWorldModelAtBoot(bctx)
	assertBootTopology(t, &Cortex{Kernel: kernel})
	if snapshot, err := db.LoadAllWorldFacts("fast"); err != nil || len(snapshot) == 0 {
		t.Fatalf("rebuilt fast cache = %d facts, %v", len(snapshot), err)
	}

	if _, err := db.GetDB().Exec(`INSERT INTO world_facts(path,depth,fingerprint,predicate,args)
		VALUES ('hello.go','fast','rev','corrupt',X'FF')`); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "hello.go"), []byte("package main\nfunc main() { println(1) }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	result, err := scanner.Refresh(ctx, root, db, kernel, opts)
	if err != nil || result == nil || !result.Full || !result.WorldApplied {
		t.Fatalf("live corrupt fast cache did not trigger a full refresh: %+v, %v", result, err)
	}
}
