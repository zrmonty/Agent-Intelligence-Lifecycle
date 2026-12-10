package cache

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/zrmonty/Agent-Intelligence-Lifecycle/internal/fingerprint"
	_ "modernc.org/sqlite"
)

// Common intelligence kinds (extensible: any string kind is supported).
const (
	KindRepoMap     = "repo-map"
	KindDecision    = "decision"
	KindResearch    = "research"
	KindStageOutput = "stage-output"
	KindContextPack = "context-pack"
	KindSkill       = "skill"
)

// Entry represents an indexed intelligence artifact in the SQLite store.
type Entry struct {
	Key          string            `json:"key"`
	Kind         string            `json:"kind"`
	Format       string            `json:"format"`
	Fingerprint  string            `json:"fingerprint"`
	ContentHash  string            `json:"content_hash"`
	GitSHA       string            `json:"git_sha"`
	Pinned       bool              `json:"pinned"`
	DepHashes    map[string]string `json:"dep_hashes,omitempty"`
	Tags         []string          `json:"tags"`
	Metadata     map[string]string `json:"metadata"`
	ArtifactPath string            `json:"artifact_path"`
	SizeBytes    int64             `json:"size_bytes"`
	TTLSeconds   int64             `json:"ttl_seconds"`
	HitCount     int64             `json:"hit_count"`
	CreatedAt    time.Time         `json:"created_at"`
	UpdatedAt    time.Time         `json:"updated_at"`
	LastHitAt    *time.Time        `json:"last_hit_at,omitempty"`
}

// IsExpired reports whether the entry has exceeded its TTL relative to now.
func (e *Entry) IsExpired(now time.Time) bool {
	if e.Pinned || e.TTLSeconds <= 0 {
		return false
	}
	return now.After(e.UpdatedAt.Add(time.Duration(e.TTLSeconds) * time.Second))
}

// PutOptions configures storing an intelligence artifact.
type PutOptions struct {
	Key         string
	Kind        string
	Format      string // "md" (default), "json", "sh", "py", etc.
	Fingerprint string
	GitSHA      string
	Pinned      bool
	DepHashes   map[string]string
	Tags        []string
	Metadata    map[string]string
	TTL         time.Duration
	Content     []byte
	Executable  bool
}

// SearchOptions configures L2 full-text lookup over cached intelligence.
type SearchOptions struct {
	Kind     string
	Tag      string
	Limit    int
	RepoRoot string // If set, entries whose dep_hashes no longer match disk are excluded.
}

// SearchResult pairs a matched Entry with its content and relevance score.
type SearchResult struct {
	Entry   Entry   `json:"entry"`
	Content string  `json:"content"`
	Score   float64 `json:"score"`
}

// ListFilter filters cached intelligence entries.
type ListFilter struct {
	Kind           string
	Tag            string
	Prefix         string
	IncludeExpired bool
}

// InvalidateFilter selects entries to invalidate.
type InvalidateFilter struct {
	Key           string
	Kind          string
	Tag           string
	CurrentGitSHA string
	RepoRoot      string
	StaleOnly     bool
	All           bool
}

// Stats summarizes cache health and usage.
type Stats struct {
	TotalEntries   int64            `json:"total_entries"`
	ExpiredEntries int64            `json:"expired_entries"`
	TotalHits      int64            `json:"total_hits"`
	TotalBytes     int64            `json:"total_bytes"`
	ByKind         map[string]int64 `json:"by_kind"`
}

// Store manages the hybrid SQLite metadata index and human-readable Markdown/JSON artifact store.
type Store struct {
	dir string
	db  *sql.DB
}

// Open opens or initializes the cache store at cacheDir.
func Open(cacheDir string) (*Store, error) {
	if err := os.MkdirAll(filepath.Join(cacheDir, "artifacts"), 0o755); err != nil {
		return nil, fmt.Errorf("create cache dir: %w", err)
	}

	dbPath := filepath.Join(cacheDir, "index.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("open sqlite index: %w", err)
	}
	db.SetMaxOpenConns(1)

	s := &Store{dir: cacheDir, db: db}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

// Close closes the underlying SQLite connection.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// Dir returns the root directory of the cache store.
func (s *Store) Dir() string {
	return s.dir
}

// ArtifactFullPath resolves an entry's relative artifact path to an absolute filesystem path.
func (s *Store) ArtifactFullPath(e *Entry) string {
	return filepath.Join(s.dir, e.ArtifactPath)
}

func (s *Store) migrate() error {
	pragmas := []string{
		`PRAGMA auto_vacuum=INCREMENTAL;`,
		`PRAGMA journal_mode=WAL;`,
		`PRAGMA busy_timeout=5000;`,
		`PRAGMA foreign_keys=ON;`,
	}
	for _, p := range pragmas {
		if _, err := s.db.Exec(p); err != nil {
			return fmt.Errorf("sqlite pragma %q: %w", p, err)
		}
	}

	schema := `
CREATE TABLE IF NOT EXISTS entries (
	key TEXT PRIMARY KEY,
	kind TEXT NOT NULL,
	format TEXT NOT NULL DEFAULT 'md',
	fingerprint TEXT NOT NULL DEFAULT '',
	content_hash TEXT NOT NULL,
	git_sha TEXT NOT NULL DEFAULT '',
	pinned INTEGER NOT NULL DEFAULT 0,
	dep_hashes_json TEXT NOT NULL DEFAULT '{}',
	metadata_json TEXT NOT NULL DEFAULT '{}',
	artifact_path TEXT NOT NULL,
	size_bytes INTEGER NOT NULL DEFAULT 0,
	ttl_seconds INTEGER NOT NULL DEFAULT 0,
	hit_count INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	last_hit_at TEXT
);

CREATE TABLE IF NOT EXISTS entry_tags (
	entry_key TEXT NOT NULL,
	tag TEXT NOT NULL,
	PRIMARY KEY (entry_key, tag),
	FOREIGN KEY (entry_key) REFERENCES entries(key) ON DELETE CASCADE
);

CREATE VIRTUAL TABLE IF NOT EXISTS entries_fts USING fts5(
	key UNINDEXED,
	kind,
	tags,
	body
);

CREATE TABLE IF NOT EXISTS cache_metrics (
	tier TEXT PRIMARY KEY,
	hits INTEGER NOT NULL DEFAULT 0,
	misses INTEGER NOT NULL DEFAULT 0,
	bytes_served INTEGER NOT NULL DEFAULT 0
);

CREATE INDEX IF NOT EXISTS idx_entries_kind ON entries(kind);
CREATE INDEX IF NOT EXISTS idx_entries_git_sha ON entries(git_sha);
CREATE INDEX IF NOT EXISTS idx_entry_tags_tag ON entry_tags(tag);
`
	if _, err := s.db.Exec(schema); err != nil {
		return fmt.Errorf("migrate sqlite schema: %w", err)
	}

	// Backward-compatible additive migrations for pre-existing index.db files.
	_, _ = s.db.Exec(`ALTER TABLE entries ADD COLUMN pinned INTEGER NOT NULL DEFAULT 0`)
	_, _ = s.db.Exec(`ALTER TABLE entries ADD COLUMN dep_hashes_json TEXT NOT NULL DEFAULT '{}'`)
	return nil
}

// Put writes the artifact content to disk and upserts its metadata in SQLite.
func (s *Store) Put(opts PutOptions) (*Entry, error) {
	if strings.TrimSpace(opts.Key) == "" {
		return nil, errors.New("cache key is required")
	}
	kind := sanitizeSegment(opts.Kind)
	if kind == "" {
		kind = "generic"
	}
	format := strings.ToLower(strings.TrimSpace(opts.Format))
	if format == "" {
		format = "md"
	}

	contentHash := fingerprint.HashBytes(opts.Content)
	safeKey := sanitizeSegment(opts.Key)
	if len(safeKey) > 64 {
		safeKey = safeKey[:64]
	}
	fileName := fmt.Sprintf("%s-%s.%s", safeKey, contentHash[:12], format)
	relPath := filepath.ToSlash(filepath.Join("artifacts", kind, fileName))
	absPath := filepath.Join(s.dir, relPath)

	if err := os.MkdirAll(filepath.Dir(absPath), 0o755); err != nil {
		return nil, fmt.Errorf("create artifact dir: %w", err)
	}
	perm := os.FileMode(0o644)
	if opts.Executable {
		perm = 0o755
	}
	if err := writeFileAtomic(absPath, opts.Content, perm); err != nil {
		return nil, fmt.Errorf("write artifact: %w", err)
	}

	// Capture previous artifact path to clean up if content changed.
	var prevRelPath string
	_ = s.db.QueryRow(`SELECT artifact_path FROM entries WHERE key = ?`, opts.Key).Scan(&prevRelPath)

	now := time.Now().UTC()
	nowStr := now.Format(time.RFC3339Nano)
	metaJSON := "{}"
	if len(opts.Metadata) > 0 {
		b, err := json.Marshal(opts.Metadata)
		if err != nil {
			return nil, fmt.Errorf("marshal metadata: %w", err)
		}
		metaJSON = string(b)
	}
	depJSON := "{}"
	if len(opts.DepHashes) > 0 {
		b, err := json.Marshal(opts.DepHashes)
		if err != nil {
			return nil, fmt.Errorf("marshal dep_hashes: %w", err)
		}
		depJSON = string(b)
	}
	pinnedInt := 0
	if opts.Pinned {
		pinnedInt = 1
	}

	ttlSec := int64(opts.TTL.Seconds())

	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	_, err = tx.Exec(`
INSERT INTO entries (
	key, kind, format, fingerprint, content_hash, git_sha, pinned, dep_hashes_json,
	metadata_json, artifact_path, size_bytes, ttl_seconds,
	hit_count, created_at, updated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?)
ON CONFLICT(key) DO UPDATE SET
	kind = excluded.kind,
	format = excluded.format,
	fingerprint = excluded.fingerprint,
	content_hash = excluded.content_hash,
	git_sha = excluded.git_sha,
	pinned = excluded.pinned,
	dep_hashes_json = excluded.dep_hashes_json,
	metadata_json = excluded.metadata_json,
	artifact_path = excluded.artifact_path,
	size_bytes = excluded.size_bytes,
	ttl_seconds = excluded.ttl_seconds,
	updated_at = excluded.updated_at
`,
		opts.Key, kind, format, opts.Fingerprint, contentHash, opts.GitSHA, pinnedInt, depJSON,
		metaJSON, relPath, int64(len(opts.Content)), ttlSec,
		nowStr, nowStr,
	)
	if err != nil {
		return nil, fmt.Errorf("upsert cache entry: %w", err)
	}

	if _, err := tx.Exec(`DELETE FROM entry_tags WHERE entry_key = ?`, opts.Key); err != nil {
		return nil, err
	}
	seenTags := make(map[string]bool)
	var cleanTags []string
	for _, t := range opts.Tags {
		t = strings.TrimSpace(strings.ToLower(t))
		if t == "" || seenTags[t] {
			continue
		}
		seenTags[t] = true
		cleanTags = append(cleanTags, t)
		if _, err := tx.Exec(`INSERT INTO entry_tags (entry_key, tag) VALUES (?, ?)`, opts.Key, t); err != nil {
			return nil, err
		}
	}

	// Keep FTS5 index synchronized for L2 fuzzy keyword lookup.
	_, _ = tx.Exec(`DELETE FROM entries_fts WHERE key = ?`, opts.Key)
	ftsBody := opts.Key + "\n" + string(opts.Content)
	if len(ftsBody) > 65536 {
		ftsBody = ftsBody[:65536]
	}
	if _, err := tx.Exec(
		`INSERT INTO entries_fts (key, kind, tags, body) VALUES (?, ?, ?, ?)`,
		opts.Key, kind, strings.Join(cleanTags, " "), ftsBody,
	); err != nil {
		return nil, fmt.Errorf("index fts entry: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}

	if prevRelPath != "" && prevRelPath != relPath {
		_ = os.Remove(filepath.Join(s.dir, prevRelPath))
	}

	return &Entry{
		Key:          opts.Key,
		Kind:         kind,
		Format:       format,
		Fingerprint:  opts.Fingerprint,
		ContentHash:  contentHash,
		GitSHA:       opts.GitSHA,
		Pinned:       opts.Pinned,
		DepHashes:    opts.DepHashes,
		Tags:         cleanTags,
		Metadata:     opts.Metadata,
		ArtifactPath: relPath,
		SizeBytes:    int64(len(opts.Content)),
		TTLSeconds:   ttlSec,
		CreatedAt:    now,
		UpdatedAt:    now,
	}, nil
}

// PutOrMerge stores an entry, or updates an existing non-pinned entry of the same kind in place
// when their normalized word-set Jaccard similarity meets or exceeds minSimilarity (default 0.85).
// Returns the stored entry and the existing key it merged into (empty if stored under opts.Key).
func (s *Store) PutOrMerge(opts PutOptions, minSimilarity float64) (*Entry, string, error) {
	if minSimilarity <= 0 {
		minSimilarity = 0.85
	}
	if opts.Key != "" {
		if _, err := s.getEntry(opts.Key); err == nil {
			e, perr := s.Put(opts)
			return e, "", perr
		}
	}

	newTokens := tokenizeSet(string(opts.Content))
	if len(newTokens) >= 4 {
		var qWords []string
		for tok := range newTokens {
			qWords = append(qWords, tok)
			if len(qWords) >= 12 {
				break
			}
		}
		candidates, err := s.Search(strings.Join(qWords, " "), SearchOptions{
			Kind:  opts.Kind,
			Limit: 8,
		})
		if err == nil {
			var bestEntry *Entry
			bestSim := 0.0
			for i := range candidates {
				c := &candidates[i]
				if c.Entry.Pinned {
					continue
				}
				sim := jaccardSimilarity(newTokens, tokenizeSet(c.Content))
				if sim >= minSimilarity && sim > bestSim {
					bestSim = sim
					bestEntry = &c.Entry
				}
			}
			if bestEntry != nil {
				merged := opts
				merged.Key = bestEntry.Key
				merged.Tags = mergeUniqueStrings(bestEntry.Tags, opts.Tags)
				e, perr := s.Put(merged)
				return e, bestEntry.Key, perr
			}
		}
	}

	e, err := s.Put(opts)
	return e, "", err
}

func tokenizeSet(s string) map[string]struct{} {
	out := make(map[string]struct{})
	var cur strings.Builder
	flush := func() {
		if cur.Len() >= 2 {
			out[cur.String()] = struct{}{}
		}
		cur.Reset()
	}
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			cur.WriteRune(r)
		} else {
			flush()
		}
	}
	flush()
	return out
}

func jaccardSimilarity(a, b map[string]struct{}) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	inter := 0
	for k := range a {
		if _, ok := b[k]; ok {
			inter++
		}
	}
	union := len(a) + len(b) - inter
	if union == 0 {
		return 0
	}
	return float64(inter) / float64(union)
}

func mergeUniqueStrings(a, b []string) []string {
	seen := make(map[string]struct{}, len(a)+len(b))
	var out []string
	for _, list := range [][]string{a, b} {
		for _, v := range list {
			t := strings.ToLower(strings.TrimSpace(v))
			if t == "" {
				continue
			}
			if _, ok := seen[t]; !ok {
				seen[t] = struct{}{}
				out = append(out, t)
			}
		}
	}
	return out
}

// Get retrieves an entry if it exists, is not expired, and matches expectedFingerprint (when non-empty).
// On a cache hit, hit_count and last_hit_at are incremented.
func (s *Store) Get(key, expectedFingerprint string) (*Entry, []byte, bool, error) {
	entry, err := s.getEntry(key)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, false, nil
	}
	if err != nil {
		return nil, nil, false, err
	}

	now := time.Now().UTC()
	if entry.IsExpired(now) {
		return nil, nil, false, nil
	}
	if expectedFingerprint != "" && entry.Fingerprint != expectedFingerprint {
		return nil, nil, false, nil
	}

	data, err := os.ReadFile(s.ArtifactFullPath(entry))
	if err != nil {
		if os.IsNotExist(err) {
			// Artifact missing on disk; treat as cache miss.
			return nil, nil, false, nil
		}
		return nil, nil, false, err
	}

	nowStr := now.Format(time.RFC3339Nano)
	_, _ = s.db.Exec(`UPDATE entries SET hit_count = hit_count + 1, last_hit_at = ? WHERE key = ?`, nowStr, key)
	s.RecordMetric("l1", true, int64(len(data)))
	entry.HitCount++
	entry.LastHitAt = &now

	return entry, data, true, nil
}

// GetLatest retrieves an entry by key regardless of fingerprint or TTL.
func (s *Store) GetLatest(key string) (*Entry, []byte, bool, error) {
	entry, err := s.getEntry(key)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, false, nil
	}
	if err != nil {
		return nil, nil, false, err
	}
	data, err := os.ReadFile(s.ArtifactFullPath(entry))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil, false, nil
		}
		return nil, nil, false, err
	}
	return entry, data, true, nil
}

// List returns cached entries matching the filter.
func (s *Store) List(filter ListFilter) ([]Entry, error) {
	query := `SELECT DISTINCT e.key, e.kind, e.format, e.fingerprint, e.content_hash, e.git_sha,
		e.pinned, e.dep_hashes_json, e.metadata_json, e.artifact_path, e.size_bytes, e.ttl_seconds, e.hit_count,
		e.created_at, e.updated_at, e.last_hit_at
		FROM entries e`
	var joins []string
	var where []string
	var args []any

	if filter.Tag != "" {
		joins = append(joins, `JOIN entry_tags t ON t.entry_key = e.key`)
		where = append(where, `t.tag = ?`)
		args = append(args, strings.ToLower(strings.TrimSpace(filter.Tag)))
	}
	if filter.Kind != "" {
		where = append(where, `e.kind = ?`)
		args = append(args, sanitizeSegment(filter.Kind))
	}
	if filter.Prefix != "" {
		where = append(where, `e.key LIKE ?`)
		args = append(args, filter.Prefix+"%")
	}

	if len(joins) > 0 {
		query += " " + strings.Join(joins, " ")
	}
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	query += " ORDER BY e.updated_at DESC"

	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	now := time.Now().UTC()
	var results []Entry
	for rows.Next() {
		e, err := scanEntry(rows)
		if err != nil {
			return nil, err
		}
		if !filter.IncludeExpired && e.IsExpired(now) {
			continue
		}
		results = append(results, e)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	for i := range results {
		tags, err := s.getTags(results[i].Key)
		if err == nil {
			results[i].Tags = tags
		}
	}
	return results, nil
}

// Search performs L2 full-text search (SQLite FTS5 + BM25) over cached intelligence.
func (s *Store) Search(query string, opts SearchOptions) ([]SearchResult, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, nil
	}
	limit := opts.Limit
	if limit <= 0 {
		limit = 5
	}

	ftsQuery := buildFTSQuery(query)
	sqlQ := `SELECT e.key, e.kind, e.format, e.fingerprint, e.content_hash, e.git_sha,
		e.pinned, e.dep_hashes_json, e.metadata_json, e.artifact_path, e.size_bytes, e.ttl_seconds, e.hit_count,
		e.created_at, e.updated_at, e.last_hit_at, bm25(entries_fts) as rank
		FROM entries_fts
		JOIN entries e ON e.key = entries_fts.key
		WHERE entries_fts MATCH ?`
	args := []any{ftsQuery}
	if opts.Kind != "" {
		sqlQ += ` AND e.kind = ?`
		args = append(args, sanitizeSegment(opts.Kind))
	}
	sqlQ += ` ORDER BY rank ASC LIMIT ?`
	args = append(args, limit*3)

	rows, err := s.db.Query(sqlQ, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	now := time.Now().UTC()
	type candidate struct {
		entry Entry
		rank  float64
	}
	var candidates []candidate
	for rows.Next() {
		var e Entry
		var pinnedInt int
		var depJSON, metaJSON, createdStr, updatedStr string
		var lastHitStr sql.NullString
		var rank float64

		if err := rows.Scan(
			&e.Key, &e.Kind, &e.Format, &e.Fingerprint, &e.ContentHash, &e.GitSHA,
			&pinnedInt, &depJSON, &metaJSON, &e.ArtifactPath, &e.SizeBytes, &e.TTLSeconds, &e.HitCount,
			&createdStr, &updatedStr, &lastHitStr, &rank,
		); err != nil {
			return nil, err
		}
		hydrateEntry(&e, pinnedInt, depJSON, metaJSON, createdStr, updatedStr, lastHitStr)
		candidates = append(candidates, candidate{entry: e, rank: rank})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	_ = rows.Close()

	var out []SearchResult
	for _, c := range candidates {
		e := c.entry
		if e.IsExpired(now) {
			continue
		}
		if opts.RepoRoot != "" && !DepsValid(&e, opts.RepoRoot) {
			continue
		}
		tags, _ := s.getTags(e.Key)
		e.Tags = tags
		if opts.Tag != "" && !containsString(tags, strings.ToLower(strings.TrimSpace(opts.Tag))) {
			continue
		}
		data, err := os.ReadFile(s.ArtifactFullPath(&e))
		if err != nil {
			continue
		}

		// Record L2 hit.
		nowStr := now.Format(time.RFC3339Nano)
		_, _ = s.db.Exec(`UPDATE entries SET hit_count = hit_count + 1, last_hit_at = ? WHERE key = ?`, nowStr, e.Key)
		s.RecordMetric("l2", true, int64(len(data)))
		e.HitCount++

		out = append(out, SearchResult{
			Entry:   e,
			Content: strings.TrimSpace(string(data)),
			Score:   -c.rank, // BM25 is negative in SQLite; invert so higher = more relevant
		})
		if len(out) >= limit {
			break
		}
	}
	if len(out) == 0 {
		s.RecordMetric("l2", false, 0)
	}
	return out, nil
}

// DepsValid verifies that all dependency files recorded in e.DepHashes still exist and match their SHA-256 hash.
func DepsValid(e *Entry, repoRoot string) bool {
	if e.Pinned || len(e.DepHashes) == 0 {
		return true
	}
	for rel, expected := range e.DepHashes {
		p := rel
		if !filepath.IsAbs(p) && repoRoot != "" {
			p = filepath.Join(repoRoot, p)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return false
		}
		if fingerprint.HashBytes(data) != expected {
			return false
		}
	}
	return true
}

// Invalidate removes matching cache entries and their artifact files.
func (s *Store) Invalidate(filter InvalidateFilter) (int64, error) {
	entries, err := s.List(ListFilter{
		Kind:           filter.Kind,
		Tag:            filter.Tag,
		IncludeExpired: true,
	})
	if err != nil {
		return 0, err
	}

	now := time.Now().UTC()
	var toDelete []Entry
	for _, e := range entries {
		if filter.Key != "" && e.Key != filter.Key {
			continue
		}
		if filter.StaleOnly {
			if e.Pinned {
				continue
			}
			expired := e.IsExpired(now)
			shaMismatch := filter.CurrentGitSHA != "" && e.GitSHA != "" && e.GitSHA != filter.CurrentGitSHA
			depsChanged := !DepsValid(&e, filter.RepoRoot)
			if !expired && !shaMismatch && !depsChanged {
				continue
			}
		} else if !filter.All && filter.Key == "" && filter.Kind == "" && filter.Tag == "" {
			// Guard against accidental wipe when no selector is set.
			return 0, errors.New("invalidate requires at least one selector (key, kind, tag, stale, or all)")
		}
		toDelete = append(toDelete, e)
	}

	var deleted int64
	for _, e := range toDelete {
		res, err := s.db.Exec(`DELETE FROM entries WHERE key = ?`, e.Key)
		if err != nil {
			return deleted, err
		}
		_, _ = s.db.Exec(`DELETE FROM entries_fts WHERE key = ?`, e.Key)
		n, _ := res.RowsAffected()
		deleted += n
		_ = os.Remove(s.ArtifactFullPath(&e))
	}
	return deleted, nil
}

// Prune removes expired entries and entries older than olderThan (if > 0). Pinned entries are kept.
func (s *Store) Prune(olderThan time.Duration) (int64, error) {
	entries, err := s.List(ListFilter{IncludeExpired: true})
	if err != nil {
		return 0, err
	}
	now := time.Now().UTC()
	var deleted int64
	for _, e := range entries {
		if e.Pinned {
			continue
		}
		shouldDelete := e.IsExpired(now)
		if olderThan > 0 && now.Sub(e.UpdatedAt) > olderThan {
			shouldDelete = true
		}
		if !shouldDelete {
			continue
		}
		res, err := s.db.Exec(`DELETE FROM entries WHERE key = ?`, e.Key)
		if err != nil {
			return deleted, err
		}
		_, _ = s.db.Exec(`DELETE FROM entries_fts WHERE key = ?`, e.Key)
		n, _ := res.RowsAffected()
		deleted += n
		_ = os.Remove(s.ArtifactFullPath(&e))
	}
	if deleted > 0 {
		_, _ = s.db.Exec(`PRAGMA incremental_vacuum;`)
	}
	return deleted, nil
}

// GCResult summarizes a budget-enforcing garbage collection run.
type GCResult struct {
	Evicted     int64 `json:"evicted"`
	BytesBefore int64 `json:"bytes_before"`
	BytesAfter  int64 `json:"bytes_after"`
	Vacuumed    bool  `json:"vacuumed"`
}

// DiskUsageBytes returns total bytes on disk for index.db (+ WAL/SHM) and all artifact files.
func (s *Store) DiskUsageBytes() int64 {
	var total int64
	_ = filepath.WalkDir(s.dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if info, serr := d.Info(); serr == nil {
			total += info.Size()
		}
		return nil
	})
	return total
}

// GC enforces a maximum disk budget in bytes by evicting the lowest-value unpinned entries
// scored by (hit_count + 1) / max(age_days, 0.25) in 20% batches, removing their artifact files,
// and running VACUUM so SQLite reclaims freed pages on disk.
func (s *Store) GC(maxBytes int64) (GCResult, error) {
	before := s.DiskUsageBytes()
	res := GCResult{BytesBefore: before, BytesAfter: before}
	if maxBytes <= 0 || before <= maxBytes {
		_, _ = s.db.Exec(`PRAGMA incremental_vacuum;`)
		res.BytesAfter = s.DiskUsageBytes()
		return res, nil
	}

	entries, err := s.List(ListFilter{IncludeExpired: true})
	if err != nil {
		return res, err
	}

	var unpinned []Entry
	for _, e := range entries {
		if !e.Pinned {
			unpinned = append(unpinned, e)
		}
	}
	if len(unpinned) == 0 {
		return res, nil
	}

	now := time.Now().UTC()
	score := func(e Entry) float64 {
		ageDays := now.Sub(e.CreatedAt).Hours() / 24.0
		if ageDays < 0.25 {
			ageDays = 0.25
		}
		return float64(e.HitCount+1) / ageDays
	}

	sort.Slice(unpinned, func(i, j int) bool {
		si, sj := score(unpinned[i]), score(unpinned[j])
		if si != sj {
			return si < sj
		}
		return unpinned[i].CreatedAt.Before(unpinned[j].CreatedAt)
	})

	batchSize := len(unpinned) / 5
	if batchSize < 1 {
		batchSize = 1
	}

	idx := 0
	for idx < len(unpinned) {
		end := idx + batchSize
		if end > len(unpinned) {
			end = len(unpinned)
		}
		for _, e := range unpinned[idx:end] {
			r, err := s.db.Exec(`DELETE FROM entries WHERE key = ?`, e.Key)
			if err != nil {
				return res, err
			}
			_, _ = s.db.Exec(`DELETE FROM entries_fts WHERE key = ?`, e.Key)
			n, _ := r.RowsAffected()
			res.Evicted += n
			_ = os.Remove(s.ArtifactFullPath(&e))
		}
		idx = end

		_, _ = s.db.Exec(`VACUUM;`)
		_, _ = s.db.Exec(`PRAGMA wal_checkpoint(TRUNCATE);`)
		res.Vacuumed = true
		res.BytesAfter = s.DiskUsageBytes()
		if res.BytesAfter <= maxBytes {
			break
		}
	}

	return res, nil
}

// Stats returns aggregate statistics for the cache.
func (s *Store) Stats() (*Stats, error) {
	entries, err := s.List(ListFilter{IncludeExpired: true})
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	st := &Stats{ByKind: make(map[string]int64)}
	for _, e := range entries {
		st.TotalEntries++
		st.TotalHits += e.HitCount
		st.TotalBytes += e.SizeBytes
		st.ByKind[e.Kind]++
		if e.IsExpired(now) {
			st.ExpiredEntries++
		}
	}
	return st, nil
}

// IntegrityCheck runs SQLite PRAGMA quick_check.
func (s *Store) IntegrityCheck() error {
	var res string
	if err := s.db.QueryRow(`PRAGMA quick_check;`).Scan(&res); err != nil {
		return fmt.Errorf("sqlite quick_check failed: %w", err)
	}
	if strings.ToLower(strings.TrimSpace(res)) != "ok" {
		return fmt.Errorf("sqlite quick_check returned %q", res)
	}
	return nil
}

// RecordMetric increments hit/miss counters and bytes served for a cache tier ("l1", "l2", "l3").
func (s *Store) RecordMetric(tier string, hit bool, bytesServed int64) {
	if s == nil || s.db == nil {
		return
	}
	tier = strings.ToLower(strings.TrimSpace(tier))
	if tier == "" {
		return
	}
	var h, m int64
	if hit {
		h = 1
	} else {
		m = 1
	}
	_, _ = s.db.Exec(`
INSERT INTO cache_metrics (tier, hits, misses, bytes_served) VALUES (?, ?, ?, ?)
ON CONFLICT(tier) DO UPDATE SET
	hits = hits + excluded.hits,
	misses = misses + excluded.misses,
	bytes_served = bytes_served + excluded.bytes_served`,
		tier, h, m, bytesServed)
}

// TierMetrics summarizes hits, misses, and estimated tokens saved for a single tier.
type TierMetrics struct {
	Hits           int64   `json:"hits"`
	Misses         int64   `json:"misses"`
	HitRatePct     float64 `json:"hit_rate_pct"`
	BytesServed    int64   `json:"bytes_served"`
	EstTokensSaved int64   `json:"est_tokens_saved"`
}

// ROIStats summarizes cache efficiency across tiers.
type ROIStats struct {
	Tiers               map[string]TierMetrics `json:"tiers"`
	TotalHits           int64                  `json:"total_hits"`
	TotalMisses         int64                  `json:"total_misses"`
	OverallHitRatePct   float64                `json:"overall_hit_rate_pct"`
	TotalEstTokensSaved int64                  `json:"total_est_tokens_saved"`
	DiskBytes           int64                  `json:"disk_bytes"`
}

// ROI returns per-tier and overall cache hit rates and approximate tokens saved (~4 bytes/token).
func (s *Store) ROI() (*ROIStats, error) {
	out := &ROIStats{
		Tiers:     make(map[string]TierMetrics),
		DiskBytes: s.DiskUsageBytes(),
	}
	rows, err := s.db.Query(`SELECT tier, hits, misses, bytes_served FROM cache_metrics ORDER BY tier`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var tier string
		var tm TierMetrics
		if err := rows.Scan(&tier, &tm.Hits, &tm.Misses, &tm.BytesServed); err != nil {
			return nil, err
		}
		if total := tm.Hits + tm.Misses; total > 0 {
			tm.HitRatePct = float64(tm.Hits) * 100.0 / float64(total)
		}
		tm.EstTokensSaved = tm.BytesServed / 4
		out.Tiers[tier] = tm
		out.TotalHits += tm.Hits
		out.TotalMisses += tm.Misses
		out.TotalEstTokensSaved += tm.EstTokensSaved
	}
	if total := out.TotalHits + out.TotalMisses; total > 0 {
		out.OverallHitRatePct = float64(out.TotalHits) * 100.0 / float64(total)
	}
	return out, rows.Err()
}

// ExportItem is a portable representation of a cached intelligence entry for team sharing.
type ExportItem struct {
	Key        string            `json:"key"`
	Kind       string            `json:"kind"`
	Format     string            `json:"format"`
	Pinned     bool              `json:"pinned"`
	Tags       []string          `json:"tags,omitempty"`
	Metadata   map[string]string `json:"metadata,omitempty"`
	Executable bool              `json:"executable,omitempty"`
	Content    string            `json:"content"`
}

// ExportBundle is a git-friendly JSON bundle of portable cache knowledge (decisions, skills, research).
type ExportBundle struct {
	Version    string       `json:"version"`
	ExportedAt time.Time    `json:"exported_at"`
	Items      []ExportItem `json:"items"`
}

// Export serializes matching entries (pinned entries only by default) into an ExportBundle.
func (s *Store) Export(pinnedOnly bool, kinds []string) (*ExportBundle, error) {
	entries, err := s.List(ListFilter{IncludeExpired: false})
	if err != nil {
		return nil, err
	}
	kindSet := make(map[string]bool)
	for _, k := range kinds {
		if t := strings.TrimSpace(k); t != "" {
			kindSet[sanitizeSegment(t)] = true
		}
	}

	bundle := &ExportBundle{
		Version:    "1",
		ExportedAt: time.Now().UTC(),
	}
	for _, e := range entries {
		if pinnedOnly && !e.Pinned {
			continue
		}
		if len(kindSet) > 0 && !kindSet[e.Kind] {
			continue
		}
		data, err := os.ReadFile(s.ArtifactFullPath(&e))
		if err != nil {
			continue
		}
		bundle.Items = append(bundle.Items, ExportItem{
			Key:        e.Key,
			Kind:       e.Kind,
			Format:     e.Format,
			Pinned:     e.Pinned,
			Tags:       e.Tags,
			Metadata:   e.Metadata,
			Executable: e.Kind == KindSkill,
			Content:    string(data),
		})
	}
	return bundle, nil
}

// Import loads an ExportBundle into the local cache store.
func (s *Store) Import(bundle *ExportBundle, gitSHA string) (int, error) {
	if bundle == nil {
		return 0, nil
	}
	imported := 0
	for _, it := range bundle.Items {
		if strings.TrimSpace(it.Key) == "" {
			continue
		}
		_, err := s.Put(PutOptions{
			Key:         it.Key,
			Kind:        it.Kind,
			Format:      it.Format,
			Fingerprint: fingerprint.Composite("import", it.Key, fingerprint.HashString(it.Content)),
			GitSHA:      gitSHA,
			Pinned:      it.Pinned,
			Tags:        it.Tags,
			Metadata:    it.Metadata,
			Executable:  it.Executable || it.Kind == KindSkill,
			Content:     []byte(it.Content),
		})
		if err != nil {
			return imported, err
		}
		imported++
	}
	return imported, nil
}

func (s *Store) getEntry(key string) (*Entry, error) {
	row := s.db.QueryRow(`SELECT key, kind, format, fingerprint, content_hash, git_sha,
		pinned, dep_hashes_json, metadata_json, artifact_path, size_bytes, ttl_seconds, hit_count,
		created_at, updated_at, last_hit_at
		FROM entries WHERE key = ?`, key)
	e, err := scanEntry(row)
	if err != nil {
		return nil, err
	}
	tags, err := s.getTags(e.Key)
	if err == nil {
		e.Tags = tags
	}
	return &e, nil
}

func (s *Store) getTags(key string) ([]string, error) {
	rows, err := s.db.Query(`SELECT tag FROM entry_tags WHERE entry_key = ? ORDER BY tag`, key)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var tags []string
	for rows.Next() {
		var t string
		if err := rows.Scan(&t); err != nil {
			return nil, err
		}
		tags = append(tags, t)
	}
	return tags, rows.Err()
}

type scanner interface {
	Scan(dest ...any) error
}

func scanEntry(row scanner) (Entry, error) {
	var e Entry
	var pinnedInt int
	var depJSON, metaJSON, createdStr, updatedStr string
	var lastHitStr sql.NullString

	err := row.Scan(
		&e.Key, &e.Kind, &e.Format, &e.Fingerprint, &e.ContentHash, &e.GitSHA,
		&pinnedInt, &depJSON, &metaJSON, &e.ArtifactPath, &e.SizeBytes, &e.TTLSeconds, &e.HitCount,
		&createdStr, &updatedStr, &lastHitStr,
	)
	if err != nil {
		return Entry{}, err
	}
	hydrateEntry(&e, pinnedInt, depJSON, metaJSON, createdStr, updatedStr, lastHitStr)
	return e, nil
}

func hydrateEntry(e *Entry, pinnedInt int, depJSON, metaJSON, createdStr, updatedStr string, lastHitStr sql.NullString) {
	e.Pinned = pinnedInt != 0
	if depJSON != "" && depJSON != "{}" {
		_ = json.Unmarshal([]byte(depJSON), &e.DepHashes)
	}
	if metaJSON != "" && metaJSON != "{}" {
		_ = json.Unmarshal([]byte(metaJSON), &e.Metadata)
	}
	e.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdStr)
	e.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updatedStr)
	if lastHitStr.Valid && lastHitStr.String != "" {
		if t, err := time.Parse(time.RFC3339Nano, lastHitStr.String); err == nil {
			e.LastHitAt = &t
		}
	}
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, perm); err != nil {
		return err
	}
	if err := os.Chmod(tmp, perm); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}

// buildFTSQuery safely tokenizes user input into an OR-weighted FTS5 query so punctuation never breaks MATCH.
func buildFTSQuery(raw string) string {
	fields := strings.Fields(raw)
	var terms []string
	for _, f := range fields {
		clean := strings.TrimFunc(f, func(r rune) bool {
			return !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-')
		})
		if clean != "" {
			terms = append(terms, `"`+strings.ReplaceAll(clean, `"`, "")+`"`)
		}
	}
	if len(terms) == 0 {
		return `""`
	}
	return strings.Join(terms, " OR ")
}

func containsString(slice []string, target string) bool {
	for _, s := range slice {
		if s == target {
			return true
		}
	}
	return false
}

func sanitizeSegment(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	for _, r := range s {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_':
			b.WriteRune(r)
		case r == ':' || r == '/' || r == ' ' || r == '.':
			b.WriteByte('-')
		}
	}
	return strings.Trim(b.String(), "-")
}
