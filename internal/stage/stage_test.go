package stage_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/zrmonty/Agent-Intelligence-Lifecycle/internal/cache"
	"github.com/zrmonty/Agent-Intelligence-Lifecycle/internal/config"
	"github.com/zrmonty/Agent-Intelligence-Lifecycle/internal/stage"
	"github.com/zrmonty/Agent-Intelligence-Lifecycle/internal/workspace"
)

func TestPipelineExpandContractAndIntelligenceCache(t *testing.T) {
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "go.mod"), []byte("module example.com/demo\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := workspace.Init(repo, workspace.InitOptions{
		ProjectName: "demo",
		Profile:     "full",
		Adapter:     "dry-run",
	}); err != nil {
		t.Fatal(err)
	}

	// Expand: add a custom stage.
	if err := workspace.AddStage(repo, "security", "Threat model & security review", true); err != nil {
		t.Fatalf("AddStage failed: %v", err)
	}
	cfg, err := config.Load(repo)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Pipeline[len(cfg.Pipeline)-1] != "security" {
		t.Fatalf("expected security stage appended to pipeline, got %v", cfg.Pipeline)
	}

	// Configure a deterministic exec adapter (cat via stdin) to verify real execution + cache hits.
	cfg.Adapters["echo-agent"] = config.AdapterConfig{
		Type:       "exec",
		Command:    "cat",
		PromptMode: "stdin",
	}
	if err := config.Save(repo, cfg); err != nil {
		t.Fatal(err)
	}

	store, err := cache.Open(cfg.CacheDir(repo))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	eng := &stage.Engine{RepoRoot: repo, Config: cfg, Store: store}

	// First run (contracted to discover -> specify via --to).
	res1, err := eng.Run(context.Background(), stage.RunOptions{
		Task:        "Add OAuth2 PKCE support",
		RunID:       "run-1",
		AdapterName: "echo-agent",
		ToStage:     "specify",
	})
	if err != nil {
		t.Fatalf("first run failed: %v", err)
	}
	if len(res1.Stages) != 2 {
		t.Fatalf("expected 2 stages (discover, specify), got %d", len(res1.Stages))
	}
	if res1.Stages[0].CacheHit || res1.Stages[1].CacheHit {
		t.Fatalf("expected cold run with no cache hits, got %+v", res1.Stages)
	}

	// Second run with identical inputs must hit the intelligence cache!
	res2, err := eng.Run(context.Background(), stage.RunOptions{
		Task:        "Add OAuth2 PKCE support",
		RunID:       "run-2",
		AdapterName: "echo-agent",
		ToStage:     "specify",
	})
	if err != nil {
		t.Fatalf("second run failed: %v", err)
	}
	if !res2.Stages[0].CacheHit || !res2.Stages[1].CacheHit {
		t.Fatalf("expected warm run with cache hits on both stages, got %+v", res2.Stages)
	}

	// Resume: run-1 stopped at specify; resuming run-1 through plan should reuse discover+specify and run plan.
	res3, err := eng.Run(context.Background(), stage.RunOptions{
		RunID:       "run-1",
		AdapterName: "echo-agent",
		ToStage:     "plan",
		Resume:      true,
	})
	if err != nil {
		t.Fatalf("resume run failed: %v", err)
	}
	if len(res3.Stages) != 3 || res3.Stages[0].Status != "resumed" || res3.Stages[1].Status != "resumed" || res3.Stages[2].Status != "ok" {
		t.Fatalf("expected resumed, resumed, ok; got %+v", res3.Stages)
	}

	// Contract: remove the custom stage.
	if err := workspace.RemoveStage(repo, "security", true); err != nil {
		t.Fatalf("RemoveStage failed: %v", err)
	}
	cfgAfter, err := config.Load(repo)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range cfgAfter.Pipeline {
		if s == "security" {
			t.Fatalf("expected security stage removed from pipeline")
		}
	}
}
