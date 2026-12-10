package cache

import (
	"os"
	"testing"
	"time"
)

func TestStorePutGetFingerprintAndTags(t *testing.T) {
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	entry, err := store.Put(PutOptions{
		Key:         "decision:sqlite",
		Kind:        KindDecision,
		Format:      "md",
		Fingerprint: "fp-v1",
		GitSHA:      "abc123",
		Tags:        []string{"storage", "sqlite"},
		Content:     []byte("# Use SQLite\nZero-CGO index."),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(store.ArtifactFullPath(entry)); err != nil {
		t.Fatalf("expected artifact file on disk: %v", err)
	}

	// Matching fingerprint -> hit and hit_count increments.
	got, data, hit, err := store.Get("decision:sqlite", "fp-v1")
	if err != nil || !hit {
		t.Fatalf("expected cache hit, got hit=%v err=%v", hit, err)
	}
	if got.HitCount != 1 || string(data) != "# Use SQLite\nZero-CGO index." {
		t.Fatalf("unexpected hit result: hits=%d data=%q", got.HitCount, string(data))
	}

	// Mismatched fingerprint -> miss.
	if _, _, hit, err := store.Get("decision:sqlite", "fp-v2"); err != nil || hit {
		t.Fatalf("expected cache miss on fingerprint mismatch, got hit=%v err=%v", hit, err)
	}

	// Tag filter returns the entry.
	listed, err := store.List(ListFilter{Tag: "sqlite"})
	if err != nil || len(listed) != 1 || listed[0].Key != "decision:sqlite" {
		t.Fatalf("expected 1 entry for tag sqlite, got %v (err=%v)", listed, err)
	}

	// Stale invalidation removes entry when git SHA changes.
	n, err := store.Invalidate(InvalidateFilter{StaleOnly: true, CurrentGitSHA: "def456"})
	if err != nil || n != 1 {
		t.Fatalf("expected 1 stale entry invalidated, got n=%d err=%v", n, err)
	}
	if _, err := os.Stat(store.ArtifactFullPath(entry)); !os.IsNotExist(err) {
		t.Fatalf("expected artifact file to be removed after invalidation")
	}
}

func TestStoreTTLExpirationAndPrune(t *testing.T) {
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	_, err = store.Put(PutOptions{
		Key:     "research:short-lived",
		Kind:    KindResearch,
		TTL:     1 * time.Second,
		Content: []byte("ephemeral"),
	})
	if err != nil {
		t.Fatal(err)
	}

	// Backdate updated_at so it's expired without sleeping.
	past := time.Now().UTC().Add(-10 * time.Second).Format(time.RFC3339Nano)
	if _, err := store.db.Exec(`UPDATE entries SET updated_at = ? WHERE key = ?`, past, "research:short-lived"); err != nil {
		t.Fatal(err)
	}

	if _, _, hit, err := store.Get("research:short-lived", ""); err != nil || hit {
		t.Fatalf("expected expired entry to miss, got hit=%v err=%v", hit, err)
	}

	pruned, err := store.Prune(0)
	if err != nil || pruned != 1 {
		t.Fatalf("expected 1 pruned entry, got %d (err=%v)", pruned, err)
	}
}

func TestStoreL2FTS5SearchPinAndDepHashes(t *testing.T) {
	repo := t.TempDir()
	depFile := repo + "/db.go"
	if err := os.WriteFile(depFile, []byte("package db // v1"), 0o644); err != nil {
		t.Fatal(err)
	}

	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	// Pinned architectural decision survives stale invalidation.
	if _, err := store.Put(PutOptions{
		Key:     "decision:pooling",
		Kind:    KindDecision,
		Pinned:  true,
		GitSHA:  "oldsha",
		Tags:    []string{"database"},
		Content: []byte("Use pgbouncer transaction pooling for read replicas."),
	}); err != nil {
		t.Fatal(err)
	}

	// File-dependent research note invalidates when db.go changes.
	b, _ := os.ReadFile(depFile)
	if _, err := store.Put(PutOptions{
		Key:       "research:db-file",
		Kind:      KindResearch,
		DepHashes: map[string]string{"db.go": "wrong-hash-simulating-drift"},
		Content:   []byte("Outdated note about db.go"),
	}); err != nil {
		t.Fatal(err)
	}
	_ = b

	// L2 FTS5 search finds the valid pinned decision and skips the drifted entry.
	results, err := store.Search("pgbouncer read replicas", SearchOptions{RepoRoot: repo, Limit: 5})
	if err != nil {
		t.Fatalf("Search failed: %v", err)
	}
	if len(results) != 1 || results[0].Entry.Key != "decision:pooling" {
		t.Fatalf("expected decision:pooling, got %+v", results)
	}

	// Stale invalidation purges only the drifted entry, preserving the pinned decision.
	n, err := store.Invalidate(InvalidateFilter{StaleOnly: true, CurrentGitSHA: "newsha", RepoRoot: repo})
	if err != nil || n != 1 {
		t.Fatalf("expected 1 stale entry purged (pinned kept), got n=%d err=%v", n, err)
	}
	if _, _, hit, _ := store.Get("decision:pooling", ""); !hit {
		t.Fatalf("expected pinned decision to survive stale invalidation")
	}
}

func TestGCValueWeightedEvictionAndPinned(t *testing.T) {
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer store.Close()

	// Seed a pinned entry, a high-hit unpinned entry, and several low-hit unpinned entries.
	if _, err := store.Put(PutOptions{
		Key:     "decision:pinned",
		Kind:    KindDecision,
		Pinned:  true,
		Content: []byte("pinned evergreen decision"),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Put(PutOptions{
		Key:     "research:hot",
		Kind:    KindResearch,
		Content: []byte("frequently accessed entry"),
	}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		_, _, _, _ = store.Get("research:hot", "")
	}

	pad := make([]byte, 8192)
	for i := range pad {
		pad[i] = 'x'
	}
	for i := 0; i < 5; i++ {
		if _, err := store.Put(PutOptions{
			Key:     "research:cold-" + string(rune('a'+i)),
			Kind:    KindResearch,
			Content: pad,
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Enforce a tight cap below current size so GC must evict low-value unpinned rows and VACUUM.
	before := store.DiskUsageBytes()
	res, err := store.GC(before - 16384)
	if err != nil {
		t.Fatalf("GC failed: %v", err)
	}
	if res.Evicted == 0 || !res.Vacuumed {
		t.Fatalf("expected evictions and VACUUM, got %+v", res)
	}
	if res.BytesAfter >= res.BytesBefore {
		t.Fatalf("expected disk usage to shrink, got %+v", res)
	}
	if _, _, hit, _ := store.Get("decision:pinned", ""); !hit {
		t.Fatalf("expected pinned entry to survive GC")
	}
	if _, _, hit, _ := store.Get("research:hot", ""); !hit {
		t.Fatalf("expected high-hit entry to survive early GC batches")
	}
}

func TestPutOrMergeDeduplicatesNearDuplicates(t *testing.T) {
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	// Seed an unpinned research entry.
	if _, _, err := store.PutOrMerge(PutOptions{
		Key:     "research:pool-1",
		Kind:    KindResearch,
		Tags:    []string{"db"},
		Content: []byte("Use pgbouncer transaction pooling for read replicas in production workloads."),
	}, 0.85); err != nil {
		t.Fatal(err)
	}

	// Nearly identical content under a different key should merge into research:pool-1.
	entry, mergedInto, err := store.PutOrMerge(PutOptions{
		Key:     "research:pool-2",
		Kind:    KindResearch,
		Tags:    []string{"postgres"},
		Content: []byte("Use pgbouncer transaction pooling for read replicas in production workloads!"),
	}, 0.85)
	if err != nil {
		t.Fatal(err)
	}
	if mergedInto != "research:pool-1" || entry.Key != "research:pool-1" {
		t.Fatalf("expected merge into research:pool-1, got key=%q mergedInto=%q", entry.Key, mergedInto)
	}
	entries, _ := store.List(ListFilter{Kind: KindResearch})
	if len(entries) != 1 {
		t.Fatalf("expected 1 deduplicated entry, got %d", len(entries))
	}
}

func TestExportImportAndROI(t *testing.T) {
	src, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()

	if _, err := src.Put(PutOptions{
		Key:     "decision:team-std",
		Kind:    KindDecision,
		Pinned:  true,
		Tags:    []string{"team"},
		Content: []byte("Use structured JSON logs in production."),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := src.Put(PutOptions{
		Key:     "research:scratch",
		Kind:    KindResearch,
		Pinned:  false,
		Content: []byte("Temporary note"),
	}); err != nil {
		t.Fatal(err)
	}
	// Trigger an L1 hit and verify ROI records it.
	if _, _, hit, _ := src.Get("decision:team-std", ""); !hit {
		t.Fatalf("expected L1 hit")
	}
	roi, err := src.ROI()
	if err != nil || roi.TotalHits < 1 || roi.TotalEstTokensSaved == 0 {
		t.Fatalf("expected positive ROI metrics, got %+v err=%v", roi, err)
	}

	// Export pinned-only bundle and import into a fresh store.
	bundle, err := src.Export(true, nil)
	if err != nil || len(bundle.Items) != 1 {
		t.Fatalf("expected 1 pinned exported item, got %+v err=%v", bundle, err)
	}

	dst, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer dst.Close()

	n, err := dst.Import(bundle, "abc123")
	if err != nil || n != 1 {
		t.Fatalf("expected 1 imported item, got n=%d err=%v", n, err)
	}
	if _, _, hit, _ := dst.Get("decision:team-std", ""); !hit {
		t.Fatalf("expected imported decision to be readable")
	}
}
