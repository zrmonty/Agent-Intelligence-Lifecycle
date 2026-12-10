package icm

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/zrmonty/Agent-Intelligence-Lifecycle/internal/cache"
	"github.com/zrmonty/Agent-Intelligence-Lifecycle/internal/config"
)

func TestClassifyLayer(t *testing.T) {
	cases := []struct {
		path string
		want int
	}{
		{"CLAUDE.md", 0},
		{"CONTEXT.md", 1},
		{"ROADMAP.md", 1},
		{"00-spec-and-gap/CONTEXT.md", 2},
		{"00-spec-and-gap/details.md", 3},
		{"_reference/decisions.md", 3},
		{"_reference/transcripts/kickoff.md", 3},
		{"_working/status.md", 4},
	}
	for _, tc := range cases {
		got, _ := ClassifyLayer(tc.path)
		if got != tc.want {
			t.Errorf("ClassifyLayer(%q) = %d, want %d", tc.path, got, tc.want)
		}
	}
}

func TestICMInitSyncIncrementalMediaAndUpstream(t *testing.T) {
	repo := t.TempDir()
	brainDir := filepath.Join(repo, "brain")
	upstreamDir := t.TempDir()

	if err := Init(brainDir, "demo-project", false); err != nil {
		t.Fatalf("Init failed: %v", err)
	}
	// Add a transcript and a photo/diagram in _reference, plus an upstream brain doc.
	if err := os.WriteFile(filepath.Join(brainDir, "_reference", "transcripts", "sync-01.md"), []byte("Kickoff notes"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(brainDir, "_reference", "media", "arch.png"), []byte{0x89, 0x50, 0x4E, 0x47}, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(upstreamDir, "TOP.md"), []byte("# Org CoE Standards"), 0o644); err != nil {
		t.Fatal(err)
	}

	store, err := cache.Open(filepath.Join(repo, ".ailc", "cache"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	cfg := &config.Config{
		ICM: config.ICMConfig{
			Enabled:        true,
			Dir:            "brain",
			AutoSync:       true,
			UpstreamBrains: []string{upstreamDir},
		},
	}

	// First sync indexes all local + upstream docs + 1 media manifest.
	r1, err := Sync(repo, cfg, store, false)
	if err != nil {
		t.Fatalf("first sync failed: %v", err)
	}
	if r1.Sources != 2 || r1.Updated == 0 || r1.MediaAssets != 1 {
		t.Fatalf("unexpected first sync result: %+v", r1)
	}

	// Second sync with no changes must be 100% cache hits.
	r2, err := Sync(repo, cfg, store, false)
	if err != nil {
		t.Fatalf("second sync failed: %v", err)
	}
	if r2.Updated != 0 || r2.Cached != r1.Updated {
		t.Fatalf("expected all cached on second sync, got %+v (first=%+v)", r2, r1)
	}

	// Layer-filtered retrieval only returns requested layers (e.g., Layer 0).
	layer0, err := CollectLayers(store, []int{0})
	if err != nil {
		t.Fatal(err)
	}
	if len(layer0) != 2 { // local CLAUDE.md + upstream TOP.md
		t.Fatalf("expected 2 layer-0 docs (local + upstream), got %d", len(layer0))
	}

	// Removing a file prunes its stale cache entry on next sync.
	if err := os.Remove(filepath.Join(brainDir, "_reference", "transcripts", "sync-01.md")); err != nil {
		t.Fatal(err)
	}
	r3, err := Sync(repo, cfg, store, false)
	if err != nil {
		t.Fatal(err)
	}
	if r3.Pruned != 1 {
		t.Fatalf("expected 1 pruned entry after file deletion, got %+v", r3)
	}
}
