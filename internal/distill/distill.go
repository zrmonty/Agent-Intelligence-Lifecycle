package distill

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/zrmonty/Agent-Intelligence-Lifecycle/internal/adapter"
	"github.com/zrmonty/Agent-Intelligence-Lifecycle/internal/cache"
	"github.com/zrmonty/Agent-Intelligence-Lifecycle/internal/config"
	"github.com/zrmonty/Agent-Intelligence-Lifecycle/internal/fingerprint"
	"github.com/zrmonty/Agent-Intelligence-Lifecycle/internal/skill"
)

// Item is a single reusable artifact extracted from a transcript or session log.
type Item struct {
	Key         string   `json:"key"`
	Kind        string   `json:"kind"` // "decision", "research", "skill"
	Format      string   `json:"format,omitempty"`
	Description string   `json:"description,omitempty"`
	Tags        []string `json:"tags,omitempty"`
	Content     string   `json:"content"`
}

// Options configures transcript distillation.
type Options struct {
	SourceName  string
	Transcript  string
	AdapterName string
	KindHint    string // "auto", "decision", "research", "skill"
	Tags        []string
	Pin         bool
}

// Result summarizes what was distilled and stored in the cache.
type Result struct {
	Items   []Item `json:"items"`
	Stored  int    `json:"stored"`
	Adapter string `json:"adapter"`
}

// Run extracts reusable intelligence (decisions, gotchas/research, or L3 skills) from a raw
// transcript or log file and stores them directly in the intelligence cache.
func Run(ctx context.Context, store *cache.Store, cfg *config.Config, repoRoot string, opts Options) (*Result, error) {
	if strings.TrimSpace(opts.Transcript) == "" {
		return nil, fmt.Errorf("transcript input is empty")
	}

	adapterName := opts.AdapterName
	if adapterName == "" {
		adapterName = cfg.DefaultAdapter
	}
	adpCfg, ok := cfg.Adapters[adapterName]
	if !ok {
		return nil, fmt.Errorf("unknown adapter %q", adapterName)
	}
	adp, err := adapter.Resolve(adapterName, adpCfg)
	if err != nil {
		return nil, err
	}

	kindHint := opts.KindHint
	if kindHint == "" {
		kindHint = "auto"
	}

	prompt := fmt.Sprintf(`Distill the following transcript into reusable intelligence artifacts.
Focus on durable architectural decisions (kind="decision"), reusable research/gotchas (kind="research"), or deterministic scripts (kind="skill").
Kind hint: %s

Return ONLY a JSON array of objects with this exact schema:
[
  {
    "key": "decision:short-kebab-name",
    "kind": "decision",
    "format": "md",
    "description": "One-line summary",
    "tags": ["tag1", "tag2"],
    "content": "Concise markdown or executable script"
  }
]

Transcript (%s):
%s
`, kindHint, opts.SourceName, opts.Transcript)

	resp, err := adp.Execute(ctx, adapter.Request{
		WorkDir: repoRoot,
		RunID:   "distill-" + time.Now().UTC().Format("20060102-150405"),
		Stage:   "distill",
		Task:    "Distill " + opts.SourceName,
		Prompt:  prompt,
	})
	if err != nil {
		return nil, fmt.Errorf("distill adapter %q failed: %w", adapterName, err)
	}

	var items []Item
	if resp.DryRun {
		// Deterministic offline fallback so dry-run / heuristic distillation still works cleanly.
		items = heuristicExtract(opts)
	} else {
		items, err = parseDistilledJSON(resp.Output)
		if err != nil {
			// Fallback: store the adapter's plain-text distillation as a single research/decision artifact.
			kind := kindHint
			if kind == "auto" {
				kind = cache.KindResearch
			}
			items = []Item{{
				Key:     fmt.Sprintf("%s:distilled-%s", kind, fingerprint.HashString(opts.Transcript)[:8]),
				Kind:    kind,
				Format:  "md",
				Tags:    []string{"distilled"},
				Content: strings.TrimSpace(resp.Output),
			}}
		}
	}

	gitState := fingerprint.InspectGit(repoRoot)
	ttl := cfg.Cache.ParsedDefaultTTL()
	stored := 0

	for _, it := range items {
		if strings.TrimSpace(it.Content) == "" {
			continue
		}
		tags := append([]string{"distilled"}, it.Tags...)
		tags = append(tags, opts.Tags...)

		if strings.ToLower(it.Kind) == cache.KindSkill {
			name := strings.TrimPrefix(it.Key, "skill:")
			if name == "" {
				name = "distilled-" + fingerprint.HashString(it.Content)[:8]
			}
			if _, err := skill.Save(store, skill.SaveOptions{
				Name:        name,
				Description: it.Description,
				Format:      it.Format,
				Tags:        tags,
				Script:      []byte(it.Content),
				GitSHA:      gitState.HEAD,
			}); err != nil {
				return nil, err
			}
			stored++
			continue
		}

		kind := it.Kind
		if kind == "" {
			kind = cache.KindResearch
		}
		key := it.Key
		if key == "" {
			key = fmt.Sprintf("%s:distilled-%s", kind, fingerprint.HashString(it.Content)[:8])
		}
		format := it.Format
		if format == "" {
			format = "md"
		}
		_, _, err := store.PutOrMerge(cache.PutOptions{
			Key:         key,
			Kind:        kind,
			Format:      format,
			Fingerprint: fingerprint.Composite("distill", key, fingerprint.HashString(it.Content)),
			GitSHA:      gitState.HEAD,
			Pinned:      opts.Pin || kind == cache.KindDecision,
			Tags:        tags,
			Metadata: map[string]string{
				"source":      opts.SourceName,
				"description": it.Description,
				"author":      fingerprint.GitAuthor(repoRoot),
			},
			TTL:     ttl,
			Content: []byte(it.Content),
		}, 0.85)
		if err != nil {
			return nil, err
		}
		stored++
	}

	return &Result{
		Items:   items,
		Stored:  stored,
		Adapter: adapterName,
	}, nil
}

func parseDistilledJSON(raw string) ([]Item, error) {
	s := strings.TrimSpace(raw)
	// Strip surrounding markdown code fence if present.
	if start := strings.Index(s, "["); start >= 0 {
		if end := strings.LastIndex(s, "]"); end > start {
			s = s[start : end+1]
		}
	}
	var items []Item
	if err := json.Unmarshal([]byte(s), &items); err != nil {
		return nil, err
	}
	return items, nil
}

func heuristicExtract(opts Options) []Item {
	kind := opts.KindHint
	if kind == "" || kind == "auto" {
		kind = cache.KindResearch
	}
	key := fmt.Sprintf("%s:transcript-%s", kind, fingerprint.HashString(opts.Transcript)[:8])
	summary := strings.TrimSpace(opts.Transcript)
	if len(summary) > 4000 {
		summary = summary[:4000] + "\n\n...(truncated)"
	}
	return []Item{{
		Key:         key,
		Kind:        kind,
		Format:      "md",
		Description: "Distilled transcript from " + opts.SourceName,
		Tags:        []string{"transcript"},
		Content:     fmt.Sprintf("# Distilled from %s\n\n%s\n", opts.SourceName, summary),
	}}
}
