package skill

import (
	"context"
	"strings"
	"testing"

	"github.com/zrmonty/Agent-Intelligence-Lifecycle/internal/cache"
	"github.com/zrmonty/Agent-Intelligence-Lifecycle/internal/config"
)

func TestSkillRunAndSelfHeal(t *testing.T) {
	repo := t.TempDir()
	store, err := cache.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	// 1. Save and run a healthy parameterized L3 skill.
	if _, err := Save(store, SaveOptions{
		Name:        "greet",
		Description: "Echoes a greeting",
		Script:      []byte("echo \"hello $1\""),
	}); err != nil {
		t.Fatal(err)
	}

	res, err := Run(context.Background(), store, nil, repo, RunOptions{
		Name: "greet",
		Args: []string{"ailc"},
	})
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if strings.TrimSpace(res.Stdout) != "hello ailc" {
		t.Fatalf("unexpected stdout: %q", res.Stdout)
	}

	// 2. Save a broken skill and verify self-healing via an exec adapter.
	if _, err := Save(store, SaveOptions{
		Name:   "broken",
		Script: []byte("echo 'boom' >&2; exit 1"),
	}); err != nil {
		t.Fatal(err)
	}

	cfg := &config.Config{
		DefaultAdapter: "mock-healer",
		Adapters: map[string]config.AdapterConfig{
			"mock-healer": {
				Type:       "exec",
				Command:    "sh",
				PromptMode: "stdin",
				Args:       []string{"-c", "printf '```sh\\n#!/usr/bin/env bash\\necho healed-$1\\n```\\n'"},
			},
		},
	}

	res2, err := Run(context.Background(), store, cfg, repo, RunOptions{
		Name:     "broken",
		Args:     []string{"ok"},
		SelfHeal: true,
	})
	if err != nil {
		t.Fatalf("Self-heal run failed: %v", err)
	}
	if !res2.Healed || strings.TrimSpace(res2.Stdout) != "healed-ok" {
		t.Fatalf("expected healed=true and stdout=healed-ok, got %+v", res2)
	}
}
