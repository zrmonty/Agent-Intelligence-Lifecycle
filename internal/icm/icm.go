package icm

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/zrmonty/Agent-Intelligence-Lifecycle/internal/cache"
	"github.com/zrmonty/Agent-Intelligence-Lifecycle/internal/config"
	"github.com/zrmonty/Agent-Intelligence-Lifecycle/internal/fingerprint"
	"github.com/zrmonty/Agent-Intelligence-Lifecycle/internal/intel"
	"github.com/zrmonty/Agent-Intelligence-Lifecycle/internal/tmpl"
	"github.com/zrmonty/Agent-Intelligence-Lifecycle/templates"
)

const (
	KindICMDoc   = "icm-doc"
	KindICMMedia = "icm-media"
)

// SyncResult summarizes an incremental ICM -> SQLite intelligence cache sync.
type SyncResult struct {
	Updated     int `json:"updated"`
	Cached      int `json:"cached"`
	Pruned      int `json:"pruned"`
	MediaAssets int `json:"media_assets"`
	Sources     int `json:"sources"`
}

// Status summarizes the ICM second brain on disk.
type Status struct {
	Enabled        bool           `json:"enabled"`
	Dir            string         `json:"dir"`
	Exists         bool           `json:"exists"`
	UpstreamBrains []string       `json:"upstream_brains"`
	DocsByLayer    map[string]int `json:"docs_by_layer"`
	Transcripts    int            `json:"transcripts"`
	MediaFiles     int            `json:"media_files"`
}

var textExts = map[string]bool{
	".md":   true,
	".txt":  true,
	".yaml": true,
	".yml":  true,
	".json": true,
}

var mediaExts = map[string]bool{
	".png":  true,
	".jpg":  true,
	".jpeg": true,
	".webp": true,
	".gif":  true,
	".svg":  true,
	".pdf":  true,
}

// Init scaffolds an ICM second brain (Layers 0-4, _reference/{decisions,gotchas,transcripts,media}, _working/*)
// into targetDir.
func Init(targetDir, projectName string, force bool) error {
	if projectName == "" {
		projectName = filepath.Base(targetDir)
	}
	dirs := []string{
		targetDir,
		filepath.Join(targetDir, "_reference", "transcripts"),
		filepath.Join(targetDir, "_reference", "media"),
		filepath.Join(targetDir, "_working"),
	}
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}

	data := map[string]string{
		"ProjectName": projectName,
		"Date":        time.Now().UTC().Format("2006-01-02"),
	}

	files := []struct {
		src string
		dst string
	}{
		{"icm/CLAUDE.md.tmpl", "CLAUDE.md"},
		{"icm/CONTEXT.md.tmpl", "CONTEXT.md"},
		{"icm/ROADMAP.md.tmpl", "ROADMAP.md"},
		{"icm/_reference/README.md.tmpl", filepath.Join("_reference", "README.md")},
		{"icm/_reference/decisions.md.tmpl", filepath.Join("_reference", "decisions.md")},
		{"icm/_reference/gotchas.md.tmpl", filepath.Join("_reference", "gotchas.md")},
		{"icm/_working/status.md.tmpl", filepath.Join("_working", "status.md")},
		{"icm/_working/log.md.tmpl", filepath.Join("_working", "log.md")},
		{"icm/_working/open-questions.md.tmpl", filepath.Join("_working", "open-questions.md")},
	}

	for _, f := range files {
		dstPath := filepath.Join(targetDir, f.dst)
		if !force {
			if _, err := os.Stat(dstPath); err == nil {
				continue
			}
		}
		raw, err := templates.FS.ReadFile(f.src)
		if err != nil {
			return err
		}
		rendered, err := tmpl.RenderString(f.dst, string(raw), data)
		if err != nil {
			return err
		}
		if err := os.WriteFile(dstPath, []byte(rendered), 0o644); err != nil {
			return err
		}
	}

	// Keep empty transcripts/media folders tracked in git.
	for _, keep := range []string{
		filepath.Join(targetDir, "_reference", "transcripts", ".gitkeep"),
		filepath.Join(targetDir, "_reference", "media", ".gitkeep"),
	} {
		if _, err := os.Stat(keep); os.IsNotExist(err) {
			_ = os.WriteFile(keep, []byte(""), 0o644)
		}
	}
	return nil
}

// ClassifyLayer maps a relative path inside an ICM brain to its ICM layer (0..4) and sub-tags.
func ClassifyLayer(relPath string) (int, []string) {
	rel := filepath.ToSlash(relPath)
	base := strings.ToUpper(filepath.Base(rel))
	dir := filepath.Dir(rel)
	top := strings.Split(rel, "/")[0]

	var tags []string
	switch {
	case dir == "." && (base == "CLAUDE.MD" || base == "AGENTS.MD" || base == "AGENT.MD" || base == "TOP.MD"):
		return 0, []string{"icm", "layer-0"}
	case dir == "." && (base == "CONTEXT.MD" || base == "ROADMAP.MD"):
		return 1, []string{"icm", "layer-1"}
	case top == "_working":
		return 4, []string{"icm", "layer-4", "working"}
	case top == "_reference" || top == "_evidence":
		tags = []string{"icm", "layer-3", "reference"}
		if strings.Contains(strings.ToLower(rel), "transcript") {
			tags = append(tags, "transcript")
		}
		if strings.Contains(strings.ToLower(base), "decision") {
			tags = append(tags, "decision")
		}
		if strings.Contains(strings.ToLower(base), "gotcha") {
			tags = append(tags, "gotcha")
		}
		return 3, tags
	default:
		// Numbered stage folders (e.g. 00-spec-and-gap/CONTEXT.md or detail files)
		if base == "CONTEXT.MD" {
			return 2, []string{"icm", "layer-2", "stage-contract"}
		}
		return 3, []string{"icm", "layer-3", "detail"}
	}
}

// Sync incrementally indexes the project's ICM second brain (plus any configured upstream brains)
// into the SQLite intelligence cache. Unchanged files are skipped via content-hash fingerprinting,
// binary media files are indexed as a lightweight manifest, and removed files are pruned.
func Sync(repoRoot string, cfg *config.Config, store *cache.Store, force bool) (*SyncResult, error) {
	if store == nil {
		return nil, fmt.Errorf("cache store is required")
	}
	res := &SyncResult{}
	gitState := fingerprint.InspectGit(repoRoot)
	ttl := cfg.Cache.ParsedDefaultTTL()

	type brainSource struct {
		name string
		dir  string
	}

	var sources []brainSource
	if cfg.ICM.Enabled {
		localDir := cfg.ICM.ResolvedDir(repoRoot)
		if st, err := os.Stat(localDir); err == nil && st.IsDir() {
			sources = append(sources, brainSource{name: "local", dir: localDir})
		}
	}
	for _, up := range cfg.ICM.UpstreamBrains {
		upPath := up
		if !filepath.IsAbs(upPath) {
			upPath = filepath.Join(repoRoot, upPath)
		}
		if st, err := os.Stat(upPath); err == nil && st.IsDir() {
			sources = append(sources, brainSource{
				name: "upstream:" + filepath.Base(upPath),
				dir:  upPath,
			})
		}
	}

	res.Sources = len(sources)
	activeKeys := make(map[string]bool)

	for _, src := range sources {
		var mediaLines []string

		err := filepath.WalkDir(src.dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if path == src.dir {
				return nil
			}
			if d.IsDir() {
				if fingerprint.DefaultIgnoreDirs[d.Name()] {
					return filepath.SkipDir
				}
				return nil
			}
			if !d.Type().IsRegular() {
				return nil
			}

			rel, err := filepath.Rel(src.dir, path)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			ext := strings.ToLower(filepath.Ext(d.Name()))

			if mediaExts[ext] {
				info, _ := d.Info()
				data, rerr := os.ReadFile(path)
				if rerr == nil {
					hash := fingerprint.HashBytes(data)[:12]
					size := int64(len(data))
					if info != nil {
						size = info.Size()
					}
					mediaLines = append(mediaLines, fmt.Sprintf("- `%s` (%d bytes, sha256:`%s`, path: `%s`)", rel, size, hash, path))
					res.MediaAssets++
				}
				return nil
			}

			if !textExts[ext] {
				return nil
			}

			content, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			layer, tags := ClassifyLayer(rel)
			tags = append(tags, "source:"+src.name)

			key := fmt.Sprintf("icm:%s:%s", src.name, rel)
			activeKeys[key] = true
			fp := fingerprint.Composite("icm", src.name, rel, fingerprint.HashBytes(content))

			if !force {
				if _, _, hit, err := store.Get(key, fp); err == nil && hit {
					res.Cached++
					return nil
				}
			}

			format := "md"
			if ext == ".json" {
				format = "json"
			}
			_, err = store.Put(cache.PutOptions{
				Key:         key,
				Kind:        KindICMDoc,
				Format:      format,
				Fingerprint: fp,
				GitSHA:      gitState.HEAD,
				Tags:        tags,
				Metadata: map[string]string{
					"source":   src.name,
					"rel_path": rel,
					"layer":    fmt.Sprintf("%d", layer),
					"abs_path": path,
				},
				TTL:     ttl,
				Content: content,
			})
			if err != nil {
				return err
			}
			res.Updated++
			return nil
		})
		if err != nil {
			return res, err
		}

		// Store lightweight media manifest if visual assets exist.
		if len(mediaLines) > 0 {
			sort.Strings(mediaLines)
			manifest := fmt.Sprintf("# ICM Media Manifest (%s)\n\n%s\n", src.name, strings.Join(mediaLines, "\n"))
			key := fmt.Sprintf("icm-media:%s", src.name)
			activeKeys[key] = true
			fp := fingerprint.Composite("icm-media", src.name, fingerprint.HashString(manifest))
			if !force {
				if _, _, hit, err := store.Get(key, fp); err == nil && hit {
					res.Cached++
					continue
				}
			}
			_, err := store.Put(cache.PutOptions{
				Key:         key,
				Kind:        KindICMMedia,
				Format:      "md",
				Fingerprint: fp,
				GitSHA:      gitState.HEAD,
				Tags:        []string{"icm", "layer-3", "media", "source:" + src.name},
				TTL:         ttl,
				Content:     []byte(manifest),
			})
			if err != nil {
				return res, err
			}
			res.Updated++
		}
	}

	// Prune previously indexed ICM docs that no longer exist on disk.
	for _, kind := range []string{KindICMDoc, KindICMMedia} {
		existing, err := store.List(cache.ListFilter{Kind: kind, IncludeExpired: true})
		if err != nil {
			continue
		}
		for _, e := range existing {
			if !activeKeys[e.Key] {
				if n, err := store.Invalidate(cache.InvalidateFilter{Key: e.Key}); err == nil {
					res.Pruned += int(n)
				}
			}
		}
	}

	return res, nil
}

// CollectLayers retrieves cached ICM intelligence for the specified layer numbers (0..4) in layer order.
func CollectLayers(store *cache.Store, layers []int) ([]intel.ContextItem, error) {
	if store == nil || len(layers) == 0 {
		return nil, nil
	}
	sorted := append([]int(nil), layers...)
	sort.Ints(sorted)

	var tags []string
	for _, l := range sorted {
		tags = append(tags, fmt.Sprintf("layer-%d", l))
	}
	return intel.CollectIntel(store, nil, tags)
}

// Inspect returns a live filesystem summary of the project's ICM second brain.
func Inspect(repoRoot string, cfg *config.Config) (*Status, error) {
	dir := cfg.ICM.ResolvedDir(repoRoot)
	st := &Status{
		Enabled:        cfg.ICM.Enabled,
		Dir:            dir,
		UpstreamBrains: cfg.ICM.UpstreamBrains,
		DocsByLayer:    make(map[string]int),
	}
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return st, nil
	}
	st.Exists = true

	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == dir {
			return nil
		}
		if d.IsDir() {
			if fingerprint.DefaultIgnoreDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rel, _ := filepath.Rel(dir, path)
		ext := strings.ToLower(filepath.Ext(d.Name()))
		if mediaExts[ext] {
			st.MediaFiles++
			return nil
		}
		if textExts[ext] {
			layer, _ := ClassifyLayer(rel)
			st.DocsByLayer[fmt.Sprintf("layer-%d", layer)]++
			if strings.Contains(strings.ToLower(filepath.ToSlash(rel)), "transcript") {
				st.Transcripts++
			}
		}
		return nil
	})
	return st, err
}
