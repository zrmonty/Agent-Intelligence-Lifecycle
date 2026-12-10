package intel

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/zrmonty/Agent-Intelligence-Lifecycle/internal/cache"
	"github.com/zrmonty/Agent-Intelligence-Lifecycle/internal/fingerprint"
)

const DefaultRepoMapKey = "repo-map:default"

// RepoMap is a structured summary of a repository's layout, tooling, and git state.
type RepoMap struct {
	Root         string               `json:"root"`
	GeneratedAt  time.Time            `json:"generated_at"`
	Git          fingerprint.GitState `json:"git"`
	Stacks       []string             `json:"stacks"`
	KeyFiles     []string             `json:"key_files"`
	TopDirs      []string             `json:"top_dirs"`
	FileCount    int                  `json:"file_count"`
	ExtensionMap map[string]int       `json:"extension_map"`
	TreeLines    []string             `json:"tree_lines"`
}

// ScanOptions configures repository scanning.
type ScanOptions struct {
	IgnoreDirs []string
	MaxDepth   int
	MaxEntries int
}

// ScanRepo inspects root and returns a RepoMap.
func ScanRepo(root string, opts ScanOptions) (*RepoMap, error) {
	if opts.MaxDepth <= 0 {
		opts.MaxDepth = 3
	}
	if opts.MaxEntries <= 0 {
		opts.MaxEntries = 120
	}

	ignore := make(map[string]bool, len(fingerprint.DefaultIgnoreDirs)+len(opts.IgnoreDirs))
	for k, v := range fingerprint.DefaultIgnoreDirs {
		ignore[k] = v
	}
	for _, d := range opts.IgnoreDirs {
		ignore[d] = true
	}

	rm := &RepoMap{
		Root:         root,
		GeneratedAt:  time.Now().UTC(),
		Git:          fingerprint.InspectGit(root),
		ExtensionMap: make(map[string]int),
	}

	stackSet := make(map[string]bool)
	keyFileMarkers := map[string]string{
		"go.mod":             "Go",
		"package.json":       "Node.js/TypeScript",
		"pyproject.toml":     "Python",
		"requirements.txt":   "Python",
		"Cargo.toml":         "Rust",
		"pom.xml":            "Java/Maven",
		"build.gradle":       "Java/Gradle",
		"Makefile":           "Make",
		"Dockerfile":         "Docker",
		"docker-compose.yml": "Docker Compose",
		"README.md":          "",
		".ailc/config.yaml":  "AILC",
	}

	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == root {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		depth := strings.Count(rel, "/") + 1

		if d.IsDir() {
			if ignore[d.Name()] {
				return filepath.SkipDir
			}
			if depth == 1 {
				rm.TopDirs = append(rm.TopDirs, d.Name())
			}
			if depth <= opts.MaxDepth && len(rm.TreeLines) < opts.MaxEntries {
				rm.TreeLines = append(rm.TreeLines, strings.Repeat("  ", depth-1)+d.Name()+"/")
			}
			return nil
		}

		rm.FileCount++
		ext := strings.ToLower(filepath.Ext(d.Name()))
		if ext == "" {
			ext = "(none)"
		}
		rm.ExtensionMap[ext]++

		if depth <= 2 {
			if stack, ok := keyFileMarkers[d.Name()]; ok {
				rm.KeyFiles = append(rm.KeyFiles, rel)
				if stack != "" {
					stackSet[stack] = true
				}
			}
		}
		if depth <= opts.MaxDepth && len(rm.TreeLines) < opts.MaxEntries {
			rm.TreeLines = append(rm.TreeLines, strings.Repeat("  ", depth-1)+d.Name())
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	for s := range stackSet {
		rm.Stacks = append(rm.Stacks, s)
	}
	sort.Strings(rm.Stacks)
	sort.Strings(rm.KeyFiles)
	sort.Strings(rm.TopDirs)
	return rm, nil
}

// RenderMarkdown formats the RepoMap as concise Markdown suitable for LLM agent context.
func (rm *RepoMap) RenderMarkdown() string {
	var b strings.Builder
	fmt.Fprintf(&b, "### Repository Summary\n")
	fmt.Fprintf(&b, "- **Git:** branch `%s`, HEAD `%s`, dirty=%v\n", rm.Git.Branch, rm.Git.HEAD, rm.Git.Dirty)
	if len(rm.Stacks) > 0 {
		fmt.Fprintf(&b, "- **Detected Stacks:** %s\n", strings.Join(rm.Stacks, ", "))
	}
	fmt.Fprintf(&b, "- **Files Indexed:** %d\n", rm.FileCount)
	if len(rm.KeyFiles) > 0 {
		fmt.Fprintf(&b, "- **Key Files:** `%s`\n", strings.Join(rm.KeyFiles, "`, `"))
	}
	if len(rm.TopDirs) > 0 {
		fmt.Fprintf(&b, "- **Top Directories:** `%s`\n", strings.Join(rm.TopDirs, "`, `"))
	}

	if len(rm.TreeLines) > 0 {
		fmt.Fprintf(&b, "\n### Directory Tree\n```text\n%s\n```\n", strings.Join(rm.TreeLines, "\n"))
	}
	return b.String()
}

// RepoFingerprint computes the fingerprint used to cache/invalidate the repository map.
func RepoFingerprint(root string, ignoreDirs []string) (string, fingerprint.GitState, error) {
	gitState := fingerprint.InspectGit(root)
	if gitState.IsRepo && !gitState.Dirty {
		return fingerprint.Composite("repo-map", gitState.Key()), gitState, nil
	}
	// If not a git repo or dirty working tree, include file tree hash.
	fileHash, _, err := fingerprint.HashFiles(root, nil, ignoreDirs)
	if err != nil {
		return "", gitState, err
	}
	return fingerprint.Composite("repo-map", gitState.Key(), fileHash), gitState, nil
}

// GetOrScanRepoMap returns a cached Markdown repo map when valid, or scans and caches a fresh one.
func GetOrScanRepoMap(root string, store *cache.Store, ignoreDirs []string, ttl time.Duration, force bool) (string, bool, error) {
	fp, gitState, err := RepoFingerprint(root, ignoreDirs)
	if err != nil {
		return "", false, err
	}

	if !force && store != nil {
		if _, data, hit, err := store.Get(DefaultRepoMapKey, fp); err == nil && hit {
			return string(data), true, nil
		}
	}

	rm, err := ScanRepo(root, ScanOptions{IgnoreDirs: ignoreDirs})
	if err != nil {
		return "", false, err
	}
	md := rm.RenderMarkdown()

	if store != nil {
		_, err = store.Put(cache.PutOptions{
			Key:         DefaultRepoMapKey,
			Kind:        cache.KindRepoMap,
			Format:      "md",
			Fingerprint: fp,
			GitSHA:      gitState.HEAD,
			Tags:        []string{"repo-map", "auto"},
			Metadata: map[string]string{
				"file_count": fmt.Sprintf("%d", rm.FileCount),
				"stacks":     strings.Join(rm.Stacks, ","),
			},
			TTL:     ttl,
			Content: []byte(md),
		})
		if err != nil {
			return "", false, err
		}

		if jsonBytes, jerr := json.MarshalIndent(rm, "", "  "); jerr == nil {
			_, _ = store.Put(cache.PutOptions{
				Key:         "repo-map:json",
				Kind:        cache.KindRepoMap,
				Format:      "json",
				Fingerprint: fp,
				GitSHA:      gitState.HEAD,
				Tags:        []string{"repo-map", "json", "auto"},
				TTL:         ttl,
				Content:     jsonBytes,
			})
		}
	}
	return md, false, nil
}

// ContextItem is an individual cached intelligence snippet included in a context pack or prompt.
type ContextItem struct {
	Key     string
	Kind    string
	Content string
}

// CollectIntel retrieves cached intelligence matching the requested kinds and tags.
func CollectIntel(store *cache.Store, kinds []string, tags []string) ([]ContextItem, error) {
	if store == nil {
		return nil, nil
	}
	seen := make(map[string]bool)
	var items []ContextItem

	addEntries := func(entries []cache.Entry) {
		for _, e := range entries {
			if seen[e.Key] {
				continue
			}
			data, err := os.ReadFile(store.ArtifactFullPath(&e))
			if err != nil {
				continue
			}
			seen[e.Key] = true
			items = append(items, ContextItem{
				Key:     e.Key,
				Kind:    e.Kind,
				Content: strings.TrimSpace(string(data)),
			})
		}
	}

	for _, k := range kinds {
		entries, err := store.List(cache.ListFilter{Kind: k})
		if err != nil {
			return nil, err
		}
		addEntries(entries)
	}
	for _, t := range tags {
		entries, err := store.List(cache.ListFilter{Tag: t})
		if err != nil {
			return nil, err
		}
		addEntries(entries)
	}
	return items, nil
}
