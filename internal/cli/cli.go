package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/zrmonty/Agent-Intelligence-Lifecycle/internal/cache"
	"github.com/zrmonty/Agent-Intelligence-Lifecycle/internal/config"
	"github.com/zrmonty/Agent-Intelligence-Lifecycle/internal/distill"
	"github.com/zrmonty/Agent-Intelligence-Lifecycle/internal/doctor"
	"github.com/zrmonty/Agent-Intelligence-Lifecycle/internal/fingerprint"
	"github.com/zrmonty/Agent-Intelligence-Lifecycle/internal/icm"
	"github.com/zrmonty/Agent-Intelligence-Lifecycle/internal/intel"
	"github.com/zrmonty/Agent-Intelligence-Lifecycle/internal/mcp"
	"github.com/zrmonty/Agent-Intelligence-Lifecycle/internal/skill"
	"github.com/zrmonty/Agent-Intelligence-Lifecycle/internal/stage"
	"github.com/zrmonty/Agent-Intelligence-Lifecycle/internal/workspace"
)

// Run is the main CLI entrypoint.
func Run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printUsage(stdout)
		return 0
	}

	cmd := args[0]
	subArgs := args[1:]

	var err error
	switch cmd {
	case "help", "-h", "--help":
		printUsage(stdout)
		return 0
	case "init":
		err = cmdInit(subArgs, stdout)
	case "run":
		err = cmdRun(subArgs, stdout)
	case "stage":
		err = cmdStage(subArgs, stdout)
	case "intel":
		err = cmdIntel(subArgs, stdout)
	case "icm":
		err = cmdICM(subArgs, stdout)
	case "cache":
		err = cmdCache(subArgs, stdout)
	case "skill":
		err = cmdSkill(subArgs, stdout)
	case "distill":
		err = cmdDistill(subArgs, stdout)
	case "mcp":
		err = cmdMCP(stdout)
	case "hooks":
		err = cmdHooks(subArgs, stdout)
	case "doctor":
		err = cmdDoctor(subArgs, stdout)
	case "onboard":
		err = cmdOnboard(stdout)
	case "adapter":
		err = cmdAdapter(subArgs, stdout)
	case "status":
		err = cmdStatus(subArgs, stdout)
	default:
		err = fmt.Errorf("unknown command %q (run `ailc help` for usage)", cmd)
	}

	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	return 0
}

func printUsage(w io.Writer) {
	fmt.Fprint(w, `ailc - Modular Agent Intelligence Lifecycle with Intelligence Caching

Usage:
  ailc <command> [subcommand] [flags]

Commands:
  init       Initialize a .ailc/ workspace with config, stages, and templates
  run        Execute the AILC pipeline (or a slice of stages) with an agent CLI adapter
  stage      Manage or render modular lifecycle stages (list, add, remove, render)
  intel      Scan repository intelligence and assemble cached context packs (scan, pack)
  icm        Manage and cache-sync your ICM second brain (init, sync, status)
  cache      Inspect and query the SQLite + Markdown/JSON intelligence cache (put, get, lookup, list, invalidate, prune, gc, export, import, roi, stats)
  skill      Manage and execute cached L3 parameterized scripts with optional self-healing (add, list, run)
  distill    Extract reusable decisions, research, or L3 skills from a transcript into the cache
  mcp        Run a local stdio MCP server exposing lookup, context packs, decisions, and skills
  hooks      Install git hooks (post-checkout, post-merge) for automatic stale cache invalidation
  doctor     Run health and onboarding checks (workspace, SQLite, hooks, adapter, ICM, MCP)
  onboard    One-command teammate setup (import seed bundle, scan repo, sync ICM, install hooks, doctor)
  adapter    List configured Agent CLI adapters (list)
  status     Show workspace status, active pipeline, and cache health

Run 'ailc <command> -h' for command-specific flags.
`)
}

func cmdInit(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	dir := fs.String("dir", ".", "Target repository root directory")
	profile := fs.String("profile", "full", "Default profile (full, standard, quick-fix, spec-only)")
	adapterName := fs.String("adapter", "dry-run", "Default agent CLI adapter (dry-run, copilot, claude, codex)")
	withICM := fs.Bool("with-icm", false, "Also scaffold a layered ICM second brain")
	icmDir := fs.String("icm-dir", "brain", "Directory for the ICM second brain (relative to repo root, or '.' for root)")
	force := fs.Bool("force", false, "Overwrite existing .ailc files")
	if err := fs.Parse(args); err != nil {
		return err
	}

	absDir, err := filepath.Abs(*dir)
	if err != nil {
		return err
	}
	if err := workspace.Init(absDir, workspace.InitOptions{
		Profile: *profile,
		Adapter: *adapterName,
		WithICM: *withICM,
		ICMDir:  *icmDir,
		Force:   *force,
	}); err != nil {
		return err
	}

	fmt.Fprintf(stdout, "Initialized AILC workspace at %s/.ailc\n", absDir)
	fmt.Fprintf(stdout, "  default profile: %s\n", *profile)
	fmt.Fprintf(stdout, "  default adapter: %s\n", *adapterName)
	if *withICM {
		fmt.Fprintf(stdout, "  ICM second brain: %s\n", *icmDir)
	}
	fmt.Fprintf(stdout, "Next: run `ailc intel scan` or `ailc run --task \"your task\"`\n")
	return nil
}

func cmdRun(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	task := fs.String("task", "", "Task description to run through the lifecycle (required)")
	profile := fs.String("profile", "", "Lifecycle profile (e.g. full, standard, quick-fix, spec-only)")
	adapterName := fs.String("adapter", "", "Agent CLI adapter name (overrides default_adapter)")
	model := fs.String("model", "", "Model name override (sets AILC_MODEL and display header)")
	fromStage := fs.String("from", "", "Start pipeline from this stage")
	toStage := fs.String("to", "", "Stop pipeline after this stage")
	only := fs.String("only", "", "Comma-separated list of specific stages to run")
	skip := fs.String("skip", "", "Comma-separated list of stages to skip")
	runID := fs.String("run-id", "", "Custom run identifier")
	resumeID := fs.String("resume", "", "Resume an existing run ID from the first incomplete stage")
	noCache := fs.Bool("no-cache", false, "Bypass intelligence cache and force fresh execution")
	renderOnly := fs.Bool("render-only", false, "Only render stage prompts without executing the adapter")
	if err := fs.Parse(args); err != nil {
		return err
	}

	effectiveRunID := *runID
	resume := false
	if strings.TrimSpace(*resumeID) != "" {
		effectiveRunID = strings.TrimSpace(*resumeID)
		resume = true
	}
	if !resume && strings.TrimSpace(*task) == "" {
		return fmt.Errorf("--task is required (or pass --resume <run-id>)")
	}

	root, cfg, store, err := openWorkspace()
	if err != nil {
		return err
	}
	defer store.Close()

	eng := &stage.Engine{
		RepoRoot: root,
		Config:   cfg,
		Store:    store,
	}

	res, err := eng.Run(context.Background(), stage.RunOptions{
		Task:         *task,
		RunID:        effectiveRunID,
		Profile:      *profile,
		AdapterName:  *adapterName,
		Model:        *model,
		FromStage:    *fromStage,
		ToStage:      *toStage,
		OnlyStages:   splitCSV(*only),
		SkipStages:   splitCSV(*skip),
		NoCache:      *noCache,
		RenderOnly:   *renderOnly,
		Resume:       resume,
		StreamWriter: os.Stderr,
	})
	if res != nil {
		fmt.Fprintf(stdout, "Run %s (adapter: %s, model: %s)\n", res.RunID, res.AdapterName, res.Model)
		tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "STAGE\tSTATUS\tDURATION\tOUTPUT")
		for _, s := range res.Stages {
			relOut, _ := filepath.Rel(root, s.OutputFile)
			if relOut == "" {
				relOut = s.OutputFile
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", s.Name, s.Status, s.Duration.Round(time.Millisecond), relOut)
		}
		_ = tw.Flush()
	}
	return err
}

func cmdStage(args []string, stdout io.Writer) error {
	if len(args) == 0 {
		return fmt.Errorf("stage requires a subcommand: list, add, remove, render")
	}
	sub := args[0]
	subArgs := args[1:]

	switch sub {
	case "list":
		root, cfg, err := openConfig()
		if err != nil {
			return err
		}
		manifests, err := stage.ListManifests(root)
		if err != nil {
			return err
		}
		inPipeline := make(map[string]int)
		for i, s := range cfg.Pipeline {
			inPipeline[s] = i + 1
		}
		tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "STAGE\tORDER\tCACHE\tDESCRIPTION")
		for _, m := range manifests {
			ord := "-"
			if idx, ok := inPipeline[m.Name]; ok {
				ord = fmt.Sprintf("%d", idx)
			}
			fmt.Fprintf(tw, "%s\t%s\t%v\t%s\n", m.Name, ord, m.Cache.Enabled, m.Description)
		}
		return tw.Flush()

	case "add":
		fs := flag.NewFlagSet("stage add", flag.ContinueOnError)
		desc := fs.String("desc", "", "Stage description")
		noPipeline := fs.Bool("no-pipeline", false, "Create stage files without adding to default pipeline")
		if err := fs.Parse(reorderFlags(subArgs, map[string]bool{"desc": true})); err != nil {
			return err
		}
		if fs.NArg() < 1 {
			return fmt.Errorf("usage: ailc stage add <name> [--desc \"...\"]")
		}
		root, _, err := openConfig()
		if err != nil {
			return err
		}
		name := fs.Arg(0)
		if err := workspace.AddStage(root, name, *desc, !*noPipeline); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Added stage %q (.ailc/stages/%s.yaml and .ailc/stages/%s.md.tmpl)\n", name, name, name)
		return nil

	case "remove":
		fs := flag.NewFlagSet("stage remove", flag.ContinueOnError)
		deleteFiles := fs.Bool("delete-files", false, "Also delete the stage manifest and prompt template files")
		if err := fs.Parse(reorderFlags(subArgs, nil)); err != nil {
			return err
		}
		if fs.NArg() < 1 {
			return fmt.Errorf("usage: ailc stage remove <name> [--delete-files]")
		}
		root, _, err := openConfig()
		if err != nil {
			return err
		}
		name := fs.Arg(0)
		if err := workspace.RemoveStage(root, name, *deleteFiles); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Removed stage %q from pipeline\n", name)
		return nil

	case "render":
		fs := flag.NewFlagSet("stage render", flag.ContinueOnError)
		task := fs.String("task", "", "Task description")
		noCache := fs.Bool("no-cache", false, "Force fresh repo scan")
		if err := fs.Parse(reorderFlags(subArgs, map[string]bool{"task": true})); err != nil {
			return err
		}
		if fs.NArg() < 1 {
			return fmt.Errorf("usage: ailc stage render <stage> --task \"...\"")
		}
		root, cfg, store, err := openWorkspace()
		if err != nil {
			return err
		}
		defer store.Close()

		eng := &stage.Engine{RepoRoot: root, Config: cfg, Store: store}
		prompt, err := eng.RenderSinglePrompt(fs.Arg(0), *task, *noCache)
		if err != nil {
			return err
		}
		fmt.Fprint(stdout, prompt)
		return nil

	default:
		return fmt.Errorf("unknown stage subcommand %q (expected: list, add, remove, render)", sub)
	}
}

func cmdIntel(args []string, stdout io.Writer) error {
	if len(args) == 0 {
		return fmt.Errorf("intel requires a subcommand: scan, pack")
	}
	sub := args[0]
	subArgs := args[1:]

	switch sub {
	case "scan":
		fs := flag.NewFlagSet("intel scan", flag.ContinueOnError)
		force := fs.Bool("force", false, "Force fresh scan even if cached repo map is valid")
		asJSON := fs.Bool("json", false, "Output JSON representation instead of Markdown")
		if err := fs.Parse(subArgs); err != nil {
			return err
		}
		root, cfg, store, err := openWorkspace()
		if err != nil {
			return err
		}
		defer store.Close()

		md, hit, err := intel.GetOrScanRepoMap(root, store, cfg.Project.IgnoreDirs, cfg.Cache.ParsedDefaultTTL(), *force)
		if err != nil {
			return err
		}
		if *asJSON {
			if _, data, ok, err := store.GetLatest("repo-map:json"); err == nil && ok {
				fmt.Fprintln(stdout, string(data))
				return nil
			}
		}
		status := "scanned & cached"
		if hit {
			status = "cache hit"
		}
		fmt.Fprintf(stdout, "<!-- repo-map (%s) -->\n%s", status, md)
		return nil

	case "pack":
		fs := flag.NewFlagSet("intel pack", flag.ContinueOnError)
		kinds := fs.String("kinds", "decision,research", "Comma-separated cache kinds to include")
		tags := fs.String("tags", "", "Comma-separated cache tags to include")
		layers := fs.String("layers", "", "Comma-separated ICM layers to include (e.g. 0,1,4)")
		noRepoMap := fs.Bool("no-repo-map", false, "Exclude repository map from context pack")
		if err := fs.Parse(subArgs); err != nil {
			return err
		}
		root, cfg, store, err := openWorkspace()
		if err != nil {
			return err
		}
		defer store.Close()

		var b strings.Builder
		b.WriteString("# AILC Context Pack\n\n")
		if !*noRepoMap {
			if md, _, err := intel.GetOrScanRepoMap(root, store, cfg.Project.IgnoreDirs, cfg.Cache.ParsedDefaultTTL(), false); err == nil {
				b.WriteString("## Repository Intelligence\n\n")
				b.WriteString(md)
				b.WriteString("\n")
			}
		}
		if *layers != "" {
			if cfg.ICM.Enabled && cfg.ICM.AutoSync {
				_, _ = icm.Sync(root, cfg, store, false)
			}
			var layerNums []int
			for _, tok := range splitCSV(*layers) {
				if n, err := strconv.Atoi(tok); err == nil {
					layerNums = append(layerNums, n)
				}
			}
			if icmItems, err := icm.CollectLayers(store, layerNums); err == nil && len(icmItems) > 0 {
				b.WriteString("## ICM Second Brain\n\n")
				for _, it := range icmItems {
					fmt.Fprintf(&b, "### [%s] %s\n\n%s\n\n", it.Kind, it.Key, it.Content)
				}
			}
		}
		items, err := intel.CollectIntel(store, splitCSV(*kinds), splitCSV(*tags))
		if err != nil {
			return err
		}
		if len(items) > 0 {
			b.WriteString("## Cached Intelligence\n\n")
			for _, it := range items {
				fmt.Fprintf(&b, "### [%s] %s\n\n%s\n\n", it.Kind, it.Key, it.Content)
			}
		}
		fmt.Fprint(stdout, b.String())
		return nil

	default:
		return fmt.Errorf("unknown intel subcommand %q (expected: scan, pack)", sub)
	}
}

func cmdICM(args []string, stdout io.Writer) error {
	if len(args) == 0 {
		return fmt.Errorf("icm requires a subcommand: init, sync, status")
	}
	sub := args[0]
	subArgs := args[1:]

	switch sub {
	case "init":
		fs := flag.NewFlagSet("icm init", flag.ContinueOnError)
		dir := fs.String("dir", "", "Target directory for ICM second brain (defaults to config icm.dir or 'brain')")
		force := fs.Bool("force", false, "Overwrite existing ICM template files")
		if err := fs.Parse(subArgs); err != nil {
			return err
		}
		root, cfg, err := openConfig()
		if err != nil {
			return err
		}
		if *dir != "" {
			cfg.ICM.Dir = *dir
		}
		if cfg.ICM.Dir == "" {
			cfg.ICM.Dir = "brain"
		}
		cfg.ICM.Enabled = true
		cfg.ICM.AutoSync = true

		targetDir := cfg.ICM.ResolvedDir(root)
		if err := icm.Init(targetDir, cfg.Project.Name, *force); err != nil {
			return err
		}
		if err := config.Save(root, cfg); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Initialized ICM second brain at %s\n", targetDir)
		fmt.Fprintf(stdout, "Next: run `ailc icm sync` to index your brain into the intelligence cache\n")
		return nil

	case "sync":
		fs := flag.NewFlagSet("icm sync", flag.ContinueOnError)
		force := fs.Bool("force", false, "Re-index all ICM files even if content hashes match")
		if err := fs.Parse(subArgs); err != nil {
			return err
		}
		root, cfg, store, err := openWorkspace()
		if err != nil {
			return err
		}
		defer store.Close()

		res, err := icm.Sync(root, cfg, store, *force)
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "ICM sync complete (sources=%d): updated=%d cached=%d pruned=%d media=%d\n",
			res.Sources, res.Updated, res.Cached, res.Pruned, res.MediaAssets)
		return nil

	case "status":
		root, cfg, err := openConfig()
		if err != nil {
			return err
		}
		st, err := icm.Inspect(root, cfg)
		if err != nil {
			return err
		}
		b, _ := json.MarshalIndent(st, "", "  ")
		fmt.Fprintln(stdout, string(b))
		return nil

	default:
		return fmt.Errorf("unknown icm subcommand %q (expected: init, sync, status)", sub)
	}
}

func cmdCache(args []string, stdout io.Writer) error {
	if len(args) == 0 {
		return fmt.Errorf("cache requires a subcommand: put, get, list, invalidate, prune, stats")
	}
	sub := args[0]
	subArgs := args[1:]

	root, cfg, store, err := openWorkspace()
	if err != nil {
		return err
	}
	defer store.Close()

	switch sub {
	case "put":
		fs := flag.NewFlagSet("cache put", flag.ContinueOnError)
		key := fs.String("key", "", "Cache entry key (required)")
		kind := fs.String("kind", cache.KindResearch, "Intelligence kind (repo-map, decision, research, stage-output, context-pack, or custom)")
		format := fs.String("format", "md", "Artifact format (md or json)")
		tags := fs.String("tags", "", "Comma-separated tags")
		files := fs.String("files", "", "Comma-separated dependency file paths to pin for invalidation")
		pin := fs.Bool("pin", false, "Pin entry so stale invalidation and prune preserve it")
		file := fs.String("file", "", "Read content from file path")
		content := fs.String("content", "", "Inline content string")
		ttlStr := fs.String("ttl", "", "Optional TTL duration (e.g. 24h)")
		if err := fs.Parse(subArgs); err != nil {
			return err
		}
		if strings.TrimSpace(*key) == "" {
			return fmt.Errorf("--key is required")
		}
		var data []byte
		switch {
		case *file != "":
			data, err = os.ReadFile(*file)
			if err != nil {
				return err
			}
		case *content != "":
			data = []byte(*content)
		default:
			data, err = io.ReadAll(os.Stdin)
			if err != nil {
				return err
			}
		}

		ttl := cfg.Cache.ParsedDefaultTTL()
		if *ttlStr != "" {
			ttl, err = time.ParseDuration(*ttlStr)
			if err != nil {
				return fmt.Errorf("invalid --ttl: %w", err)
			}
		}

		depHashes := make(map[string]string)
		for _, depPath := range splitCSV(*files) {
			full := depPath
			if !filepath.IsAbs(full) {
				full = filepath.Join(root, full)
			}
			b, rerr := os.ReadFile(full)
			if rerr != nil {
				return fmt.Errorf("read dependency file %q: %w", depPath, rerr)
			}
			depHashes[depPath] = fingerprint.HashBytes(b)
		}

		gitState := fingerprint.InspectGit(root)
		entry, err := store.Put(cache.PutOptions{
			Key:         *key,
			Kind:        *kind,
			Format:      *format,
			Fingerprint: fingerprint.Composite(*key, gitState.Key(), fingerprint.HashBytes(data)),
			GitSHA:      gitState.HEAD,
			Pinned:      *pin,
			DepHashes:   depHashes,
			Tags:        splitCSV(*tags),
			Metadata:    map[string]string{"author": fingerprint.GitAuthor(root)},
			TTL:         ttl,
			Content:     data,
		})
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Cached %s [%s] (pinned=%v) -> %s (%d bytes)\n", entry.Key, entry.Kind, entry.Pinned, entry.ArtifactPath, entry.SizeBytes)
		return nil

	case "lookup":
		fs := flag.NewFlagSet("cache lookup", flag.ContinueOnError)
		kind := fs.String("kind", "", "Filter by kind")
		tag := fs.String("tag", "", "Filter by tag")
		limit := fs.Int("limit", 5, "Maximum results")
		format := fs.String("format", "context", "Output format: context, table, or json")
		if err := fs.Parse(reorderFlags(subArgs, map[string]bool{"kind": true, "tag": true, "limit": true, "format": true})); err != nil {
			return err
		}
		query := strings.TrimSpace(strings.Join(fs.Args(), " "))
		if query == "" {
			return fmt.Errorf("usage: ailc cache lookup \"<query>\" [--kind ...] [--limit 5]")
		}
		results, err := store.Search(query, cache.SearchOptions{
			Kind:     *kind,
			Tag:      *tag,
			Limit:    *limit,
			RepoRoot: root,
		})
		if err != nil {
			return err
		}
		switch *format {
		case "json":
			b, _ := json.MarshalIndent(results, "", "  ")
			fmt.Fprintln(stdout, string(b))
		case "table":
			tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
			fmt.Fprintln(tw, "KEY\tKIND\tSCORE\tHITS\tTAGS")
			for _, r := range results {
				fmt.Fprintf(tw, "%s\t%s\t%.2f\t%d\t%s\n", r.Entry.Key, r.Entry.Kind, r.Score, r.Entry.HitCount, strings.Join(r.Entry.Tags, ","))
			}
			return tw.Flush()
		default:
			for _, r := range results {
				fmt.Fprintf(stdout, "### [%s] %s (score=%.2f)\n%s\n\n", r.Entry.Kind, r.Entry.Key, r.Score, r.Content)
			}
		}
		return nil

	case "get":
		fs := flag.NewFlagSet("cache get", flag.ContinueOnError)
		raw := fs.Bool("raw", false, "Print only raw artifact content")
		if err := fs.Parse(reorderFlags(subArgs, nil)); err != nil {
			return err
		}
		if fs.NArg() < 1 {
			return fmt.Errorf("usage: ailc cache get <key>")
		}
		entry, data, hit, err := store.Get(fs.Arg(0), "")
		if err != nil {
			return err
		}
		if !hit {
			return fmt.Errorf("cache miss for key %q", fs.Arg(0))
		}
		if *raw {
			fmt.Fprint(stdout, string(data))
			return nil
		}
		author := entry.Metadata["author"]
		if author == "" {
			author = "-"
		}
		fmt.Fprintf(stdout, "# Key: %s | Kind: %s | Author: %s | Hits: %d | Artifact: %s\n\n%s\n",
			entry.Key, entry.Kind, author, entry.HitCount, entry.ArtifactPath, string(data))
		return nil

	case "list":
		fs := flag.NewFlagSet("cache list", flag.ContinueOnError)
		kind := fs.String("kind", "", "Filter by kind")
		tag := fs.String("tag", "", "Filter by tag")
		prefix := fs.String("prefix", "", "Filter by key prefix")
		includeExpired := fs.Bool("all", false, "Include expired entries")
		if err := fs.Parse(subArgs); err != nil {
			return err
		}
		entries, err := store.List(cache.ListFilter{
			Kind:           *kind,
			Tag:            *tag,
			Prefix:         *prefix,
			IncludeExpired: *includeExpired,
		})
		if err != nil {
			return err
		}
		tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "KEY\tKIND\tAUTHOR\tHITS\tBYTES\tTAGS\tUPDATED")
		for _, e := range entries {
			author := e.Metadata["author"]
			if author == "" {
				author = "-"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%d\t%s\t%s\n",
				e.Key, e.Kind, author, e.HitCount, e.SizeBytes, strings.Join(e.Tags, ","), e.UpdatedAt.Format("2006-01-02 15:04"))
		}
		return tw.Flush()

	case "invalidate":
		fs := flag.NewFlagSet("cache invalidate", flag.ContinueOnError)
		key := fs.String("key", "", "Invalidate specific key")
		kind := fs.String("kind", "", "Invalidate all entries of this kind")
		tag := fs.String("tag", "", "Invalidate all entries with this tag")
		stale := fs.Bool("stale", false, "Invalidate expired or git-SHA-mismatched entries")
		all := fs.Bool("all", false, "Invalidate entire cache")
		if err := fs.Parse(subArgs); err != nil {
			return err
		}
		gitState := fingerprint.InspectGit(root)
		n, err := store.Invalidate(cache.InvalidateFilter{
			Key:           *key,
			Kind:          *kind,
			Tag:           *tag,
			CurrentGitSHA: gitState.HEAD,
			RepoRoot:      root,
			StaleOnly:     *stale,
			All:           *all,
		})
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Invalidated %d cache entry(ies)\n", n)
		return nil

	case "prune":
		fs := flag.NewFlagSet("cache prune", flag.ContinueOnError)
		olderThan := fs.Duration("older-than", 0, "Remove entries older than this duration (e.g. 168h)")
		if err := fs.Parse(subArgs); err != nil {
			return err
		}
		n, err := store.Prune(*olderThan)
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Pruned %d cache entry(ies)\n", n)
		return nil

	case "gc":
		fs := flag.NewFlagSet("cache gc", flag.ContinueOnError)
		maxMB := fs.Int64("max-mb", 100, "Maximum cache size in MB (evicts lowest-value unpinned entries and runs VACUUM)")
		if err := fs.Parse(subArgs); err != nil {
			return err
		}
		if *maxMB <= 0 {
			return fmt.Errorf("--max-mb must be greater than 0")
		}
		res, err := store.GC(*maxMB * 1024 * 1024)
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "GC complete: evicted %d entry(ies) (%d -> %d bytes, vacuumed=%v)\n",
			res.Evicted, res.BytesBefore, res.BytesAfter, res.Vacuumed)
		return nil

	case "export":
		fs := flag.NewFlagSet("cache export", flag.ContinueOnError)
		file := fs.String("file", "", "Output JSON path (default: .ailc/seed/cache-seed.json)")
		all := fs.Bool("all", false, "Include unpinned entries (default: pinned only)")
		kinds := fs.String("kinds", "", "Optional comma-separated kinds to export")
		if err := fs.Parse(subArgs); err != nil {
			return err
		}
		bundle, err := store.Export(!*all, splitCSV(*kinds))
		if err != nil {
			return err
		}
		outPath := *file
		if outPath == "" {
			outPath = filepath.Join(root, config.DirName, "seed", "cache-seed.json")
		}
		if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
			return err
		}
		b, err := json.MarshalIndent(bundle, "", "  ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(outPath, b, 0o644); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Exported %d cache entry(ies) -> %s\n", len(bundle.Items), outPath)
		return nil

	case "import":
		fs := flag.NewFlagSet("cache import", flag.ContinueOnError)
		file := fs.String("file", "", "Input JSON path (default: .ailc/seed/cache-seed.json)")
		if err := fs.Parse(subArgs); err != nil {
			return err
		}
		inPath := *file
		if inPath == "" {
			inPath = filepath.Join(root, config.DirName, "seed", "cache-seed.json")
		}
		b, err := os.ReadFile(inPath)
		if err != nil {
			return err
		}
		var bundle cache.ExportBundle
		if err := json.Unmarshal(b, &bundle); err != nil {
			return fmt.Errorf("parse seed bundle %q: %w", inPath, err)
		}
		gitState := fingerprint.InspectGit(root)
		n, err := store.Import(&bundle, gitState.HEAD)
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Imported %d cache entry(ies) from %s\n", n, inPath)
		return nil

	case "roi":
		roi, err := store.ROI()
		if err != nil {
			return err
		}
		b, _ := json.MarshalIndent(roi, "", "  ")
		fmt.Fprintln(stdout, string(b))
		return nil

	case "stats":
		st, err := store.Stats()
		if err != nil {
			return err
		}
		b, _ := json.MarshalIndent(st, "", "  ")
		fmt.Fprintln(stdout, string(b))
		return nil

	default:
		return fmt.Errorf("unknown cache subcommand %q (expected: put, get, lookup, list, invalidate, prune, gc, export, import, roi, stats)", sub)
	}
}

func cmdSkill(args []string, stdout io.Writer) error {
	if len(args) == 0 {
		return fmt.Errorf("skill requires a subcommand: add, list, run")
	}
	sub := args[0]
	subArgs := args[1:]

	root, cfg, store, err := openWorkspace()
	if err != nil {
		return err
	}
	defer store.Close()

	switch sub {
	case "add":
		fs := flag.NewFlagSet("skill add", flag.ContinueOnError)
		file := fs.String("file", "", "Path to script file")
		content := fs.String("content", "", "Inline script body")
		format := fs.String("format", "sh", "Script format: sh or py")
		desc := fs.String("desc", "", "Short description of what this skill does")
		tags := fs.String("tags", "", "Comma-separated tags")
		if err := fs.Parse(reorderFlags(subArgs, map[string]bool{"file": true, "content": true, "format": true, "desc": true, "tags": true})); err != nil {
			return err
		}
		if fs.NArg() < 1 {
			return fmt.Errorf("usage: ailc skill add <name> [--file script.sh | --content \"...\"]")
		}
		var body []byte
		switch {
		case *file != "":
			body, err = os.ReadFile(*file)
			if err != nil {
				return err
			}
			if *format == "sh" && strings.HasSuffix(strings.ToLower(*file), ".py") {
				*format = "py"
			}
		case *content != "":
			body = []byte(*content)
		default:
			body, err = io.ReadAll(os.Stdin)
			if err != nil {
				return err
			}
		}
		entry, err := skill.Save(store, skill.SaveOptions{
			Name:        fs.Arg(0),
			Description: *desc,
			Format:      *format,
			Tags:        splitCSV(*tags),
			Script:      body,
			GitSHA:      fingerprint.InspectGit(root).HEAD,
		})
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Saved L3 skill %s -> %s\n", entry.Key, entry.ArtifactPath)
		return nil

	case "list":
		entries, err := skill.List(store)
		if err != nil {
			return err
		}
		tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "SKILL\tFORMAT\tHITS\tDESCRIPTION")
		for _, e := range entries {
			name := strings.TrimPrefix(e.Key, "skill:")
			fmt.Fprintf(tw, "%s\t%s\t%d\t%s\n", name, e.Format, e.HitCount, e.Metadata["description"])
		}
		return tw.Flush()

	case "run":
		fs := flag.NewFlagSet("skill run", flag.ContinueOnError)
		heal := fs.Bool("heal", false, "Self-heal via configured agent adapter if the script fails")
		adapterName := fs.String("adapter", "", "Adapter to use for self-healing")
		if err := fs.Parse(reorderFlags(subArgs, map[string]bool{"adapter": true})); err != nil {
			return err
		}
		if fs.NArg() < 1 {
			return fmt.Errorf("usage: ailc skill run <name> [--heal] [-- args...]")
		}
		name := fs.Arg(0)
		var skillArgs []string
		if fs.NArg() > 1 {
			skillArgs = fs.Args()[1:]
		}
		res, err := skill.Run(context.Background(), store, cfg, root, skill.RunOptions{
			Name:        name,
			Args:        skillArgs,
			SelfHeal:    *heal,
			AdapterName: *adapterName,
		})
		if res != nil && res.Stdout != "" {
			fmt.Fprint(stdout, res.Stdout)
		}
		return err

	default:
		return fmt.Errorf("unknown skill subcommand %q (expected: add, list, run)", sub)
	}
}

func cmdDistill(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("distill", flag.ContinueOnError)
	file := fs.String("file", "", "Transcript or log file to distill (defaults to stdin)")
	adapterName := fs.String("adapter", "", "Agent adapter to run distillation")
	kind := fs.String("kind", "auto", "Hint: auto, decision, research, or skill")
	tags := fs.String("tags", "", "Comma-separated tags to attach")
	pin := fs.Bool("pin", false, "Pin distilled entries in the cache")
	if err := fs.Parse(args); err != nil {
		return err
	}

	root, cfg, store, err := openWorkspace()
	if err != nil {
		return err
	}
	defer store.Close()

	var raw []byte
	sourceName := "stdin"
	if *file != "" {
		raw, err = os.ReadFile(*file)
		if err != nil {
			return err
		}
		sourceName = filepath.Base(*file)
	} else {
		raw, err = io.ReadAll(os.Stdin)
		if err != nil {
			return err
		}
	}

	res, err := distill.Run(context.Background(), store, cfg, root, distill.Options{
		SourceName:  sourceName,
		Transcript:  string(raw),
		AdapterName: *adapterName,
		KindHint:    *kind,
		Tags:        splitCSV(*tags),
		Pin:         *pin,
	})
	if err != nil {
		return err
	}
	adpModel := "cli-default"
	if a, ok := cfg.Adapters[res.Adapter]; ok {
		adpModel = a.ResolvedModel()
	}
	fmt.Fprintf(stdout, "Distilled %d artifact(s) using adapter %q (model: %s):\n", res.Stored, res.Adapter, adpModel)
	for _, it := range res.Items {
		fmt.Fprintf(stdout, "  - [%s] %s\n", it.Kind, it.Key)
	}
	return nil
}

func cmdMCP(stdout io.Writer) error {
	root, cfg, store, err := openWorkspace()
	if err != nil {
		// Start cleanly even outside an initialized .ailc workspace so global MCP
		// registrations (copilot mcp add / claude mcp add) do not error on startup.
		srv := &mcp.Server{}
		return srv.Serve(context.Background(), os.Stdin, stdout)
	}
	defer store.Close()

	srv := &mcp.Server{
		RepoRoot: root,
		Config:   cfg,
		Store:    store,
	}
	return srv.Serve(context.Background(), os.Stdin, stdout)
}

func cmdHooks(args []string, stdout io.Writer) error {
	if len(args) == 0 || args[0] == "install" {
		root, _, err := openConfig()
		if err != nil {
			return err
		}
		installed, err := workspace.InstallGitHooks(root)
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Installed git hooks in %s/.git/hooks: %s\n", root, strings.Join(installed, ", "))
		return nil
	}
	return fmt.Errorf("unknown hooks subcommand %q (expected: install)", args[0])
}

func cmdDoctor(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "Output report as JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	root, cfg, store, err := openWorkspace()
	if err != nil {
		return err
	}
	defer store.Close()

	rep := doctor.Run(root, cfg, store)
	if *asJSON {
		b, _ := json.MarshalIndent(rep, "", "  ")
		fmt.Fprintln(stdout, string(b))
	} else {
		tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "STATUS\tCHECK\tDETAIL")
		for _, c := range rep.Checks {
			fmt.Fprintf(tw, "%s\t%s\t%s\n", c.Status, c.Name, c.Detail)
		}
		_ = tw.Flush()
	}
	if rep.Failed > 0 {
		return fmt.Errorf("doctor found %d failing check(s)", rep.Failed)
	}
	return nil
}

func cmdOnboard(stdout io.Writer) error {
	root, cfg, store, err := openWorkspace()
	if err != nil {
		return err
	}
	defer store.Close()

	gitState := fingerprint.InspectGit(root)
	seedPath := filepath.Join(root, config.DirName, "seed", "cache-seed.json")
	if b, rerr := os.ReadFile(seedPath); rerr == nil {
		var bundle cache.ExportBundle
		if jerr := json.Unmarshal(b, &bundle); jerr == nil {
			n, ierr := store.Import(&bundle, gitState.HEAD)
			if ierr != nil {
				return ierr
			}
			fmt.Fprintf(stdout, "Imported %d team seed entry(ies) from %s\n", n, seedPath)
		}
	}

	_, cachedMap, err := intel.GetOrScanRepoMap(root, store, cfg.Project.IgnoreDirs, cfg.Cache.ParsedDefaultTTL(), false)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Repo map warm (cached=%v, branch=%s)\n", cachedMap, gitState.Branch)

	if cfg.ICM.Enabled {
		syncRes, serr := icm.Sync(root, cfg, store, false)
		if serr != nil {
			return serr
		}
		fmt.Fprintf(stdout, "ICM synced (updated=%d cached=%d pruned=%d media=%d)\n", syncRes.Updated, syncRes.Cached, syncRes.Pruned, syncRes.MediaAssets)
	}

	if gitState.IsRepo {
		if installed, herr := workspace.InstallGitHooks(root); herr == nil {
			fmt.Fprintf(stdout, "Git hooks ready: %s\n", strings.Join(installed, ", "))
		}
	}

	fmt.Fprintln(stdout)
	rep := doctor.Run(root, cfg, store)
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "STATUS\tCHECK\tDETAIL")
	for _, c := range rep.Checks {
		fmt.Fprintf(tw, "%s\t%s\t%s\n", c.Status, c.Name, c.Detail)
	}
	_ = tw.Flush()
	if rep.Failed > 0 {
		return fmt.Errorf("onboard completed with %d failing doctor check(s)", rep.Failed)
	}
	return nil
}

func cmdAdapter(args []string, stdout io.Writer) error {
	if len(args) == 0 || args[0] == "list" {
		_, cfg, err := openConfig()
		if err != nil {
			return err
		}
		names := make([]string, 0, len(cfg.Adapters))
		for k := range cfg.Adapters {
			names = append(names, k)
		}
		sort.Strings(names)
		tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "ADAPTER\tDEFAULT\tTYPE\tMODEL\tCOMMAND\tDESCRIPTION")
		for _, name := range names {
			a := cfg.Adapters[name]
			def := ""
			if name == cfg.DefaultAdapter {
				def = "*"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", name, def, a.Type, a.ResolvedModel(), a.Command, a.Description)
		}
		return tw.Flush()
	}
	return fmt.Errorf("unknown adapter subcommand %q (expected: list)", args[0])
}

func cmdStatus(_ []string, stdout io.Writer) error {
	root, cfg, store, err := openWorkspace()
	if err != nil {
		return err
	}
	defer store.Close()

	gitState := fingerprint.InspectGit(root)
	st, err := store.Stats()
	if err != nil {
		return err
	}
	pipeline, _ := cfg.ResolvePipeline("")
	activeModel := "cli-default"
	if a, ok := cfg.Adapters[cfg.DefaultAdapter]; ok {
		activeModel = a.ResolvedModel()
	}

	fmt.Fprintf(stdout, "Workspace: %s\n", root)
	fmt.Fprintf(stdout, "Project:   %s\n", cfg.Project.Name)
	fmt.Fprintf(stdout, "Git:       repo=%v branch=%s head=%s dirty=%v\n", gitState.IsRepo, gitState.Branch, gitState.HEAD, gitState.Dirty)
	fmt.Fprintf(stdout, "Profile:   %s (%s)\n", cfg.DefaultProfile, strings.Join(pipeline, " -> "))
	fmt.Fprintf(stdout, "Adapter:   %s (model: %s)\n", cfg.DefaultAdapter, activeModel)
	fmt.Fprintf(stdout, "ICM Brain: enabled=%v dir=%s upstreams=%d\n", cfg.ICM.Enabled, cfg.ICM.Dir, len(cfg.ICM.UpstreamBrains))
	fmt.Fprintf(stdout, "Cache:     enabled=%v entries=%d hits=%d bytes=%d expired=%d\n",
		cfg.Cache.Enabled, st.TotalEntries, st.TotalHits, st.TotalBytes, st.ExpiredEntries)
	return nil
}

func openConfig() (string, *config.Config, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return "", nil, err
	}
	root, err := workspace.FindRoot(cwd)
	if err != nil {
		return "", nil, err
	}
	cfg, err := config.Load(root)
	if err != nil {
		return "", nil, err
	}
	return root, cfg, nil
}

func openWorkspace() (string, *config.Config, *cache.Store, error) {
	root, cfg, err := openConfig()
	if err != nil {
		return "", nil, nil, err
	}
	store, err := cache.Open(cfg.CacheDir(root))
	if err != nil {
		return "", nil, nil, err
	}
	return root, cfg, store, nil
}

func splitCSV(s string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	var out []string
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// reorderFlags moves flags before positional args so users can write either
// `ailc stage add foo --desc bar` or `ailc stage add --desc bar foo`.
func reorderFlags(args []string, valueFlags map[string]bool) []string {
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			pos = append(pos, args[i+1:]...)
			break
		}
		if strings.HasPrefix(a, "-") && len(a) > 1 {
			flags = append(flags, a)
			name := strings.TrimLeft(a, "-")
			if !strings.Contains(name, "=") && valueFlags[name] && i+1 < len(args) {
				i++
				flags = append(flags, args[i])
			}
			continue
		}
		pos = append(pos, a)
	}
	return append(flags, pos...)
}
