package doctor

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/zrmonty/Agent-Intelligence-Lifecycle/internal/cache"
	"github.com/zrmonty/Agent-Intelligence-Lifecycle/internal/config"
	"github.com/zrmonty/Agent-Intelligence-Lifecycle/internal/workspace"
)

func TestDoctorChecksHealthyWorkspace(t *testing.T) {
	repo := t.TempDir()
	if err := workspace.Init(repo, workspace.InitOptions{
		Profile: "full",
		Adapter: "dry-run",
		WithICM: true,
		ICMDir:  "brain",
	}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".mcp.json"), []byte(`{"mcpServers":{"ailc":{"command":"ailc"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, err := config.Load(repo)
	if err != nil {
		t.Fatal(err)
	}
	store, err := cache.Open(cfg.CacheDir(repo))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	rep := Run(repo, cfg, store)
	if rep.Failed != 0 {
		t.Fatalf("expected 0 failed checks, got %+v", rep)
	}
}
