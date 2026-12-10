package distill

import (
	"context"
	"testing"

	"github.com/zrmonty/Agent-Intelligence-Lifecycle/internal/cache"
	"github.com/zrmonty/Agent-Intelligence-Lifecycle/internal/config"
)

func TestDistillExtractsDecisionAndSkill(t *testing.T) {
	repo := t.TempDir()
	store, err := cache.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	mockJSON := `[{"key":"decision:grpc","kind":"decision","tags":["api"],"content":"Use gRPC for internal RPCs."},{"key":"skill:ping","kind":"skill","format":"sh","content":"echo pong"}]`
	cfg := &config.Config{
		DefaultAdapter: "mock-distiller",
		Adapters: map[string]config.AdapterConfig{
			"mock-distiller": {
				Type:       "exec",
				Command:    "sh",
				PromptMode: "stdin",
				Args:       []string{"-c", "printf '%s' '" + mockJSON + "'"},
			},
		},
	}

	res, err := Run(context.Background(), store, cfg, repo, Options{
		SourceName: "session.log",
		Transcript: "We decided to use gRPC and wrote a ping check.",
	})
	if err != nil {
		t.Fatalf("Distill failed: %v", err)
	}
	if res.Stored != 2 {
		t.Fatalf("expected 2 stored artifacts, got %d", res.Stored)
	}
	if _, _, hit, _ := store.Get("decision:grpc", ""); !hit {
		t.Fatalf("expected decision:grpc in cache")
	}
	if _, _, hit, _ := store.Get("skill:ping", ""); !hit {
		t.Fatalf("expected skill:ping in cache")
	}
}
