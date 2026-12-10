package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadMergesConfigLocalAndResolvesModel(t *testing.T) {
	repo := t.TempDir()
	dir := filepath.Join(repo, DirName)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}

	baseYAML := `version: "1"
default_adapter: copilot
adapters:
  copilot:
    type: exec
    command: copilot
    args: ["-p", "{{.Prompt}}"]
`
	localYAML := `default_adapter: claude
adapters:
  claude:
    type: exec
    command: claude
    model: claude-sonnet-4.6
    args: ["-p", "{{.Prompt}}"]
`
	if err := os.WriteFile(filepath.Join(dir, ConfigFileName), []byte(baseYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, LocalConfigFileName), []byte(localYAML), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(repo)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if cfg.DefaultAdapter != "claude" {
		t.Fatalf("expected local override default_adapter=claude, got %q", cfg.DefaultAdapter)
	}
	if got := cfg.Adapters["claude"].ResolvedModel(); got != "claude-sonnet-4.6" {
		t.Fatalf("expected resolved model claude-sonnet-4.6, got %q", got)
	}
	if got := cfg.Adapters["copilot"].ResolvedModel(); got != "cli-default" {
		t.Fatalf("expected fallback cli-default, got %q", got)
	}
}
