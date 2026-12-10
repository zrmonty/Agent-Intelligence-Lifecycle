package stage

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/zrmonty/Agent-Intelligence-Lifecycle/internal/adapter"
	"github.com/zrmonty/Agent-Intelligence-Lifecycle/internal/cache"
	"github.com/zrmonty/Agent-Intelligence-Lifecycle/internal/config"
	"github.com/zrmonty/Agent-Intelligence-Lifecycle/internal/fingerprint"
	"github.com/zrmonty/Agent-Intelligence-Lifecycle/internal/icm"
	"github.com/zrmonty/Agent-Intelligence-Lifecycle/internal/intel"
	"github.com/zrmonty/Agent-Intelligence-Lifecycle/internal/tmpl"
	"gopkg.in/yaml.v3"
)

// PromptContext is the data object passed to stage prompt templates.
type PromptContext struct {
	Task           string
	RunID          string
	Stage          string
	OutputPath     string
	Git            fingerprint.GitState
	RepoMap        string
	PriorArtifacts map[string]string
	CachedIntel    []intel.ContextItem
}

// RunOptions controls a pipeline execution.
type RunOptions struct {
	Task         string
	RunID        string
	Profile      string
	AdapterName  string
	Model        string // Optional model override for display and AILC_MODEL env.
	FromStage    string
	ToStage     string
	OnlyStages   []string
	SkipStages   []string
	NoCache      bool
	RenderOnly   bool
	Resume       bool      // Resume an existing RunID from the first incomplete stage.
	StreamWriter io.Writer // Optional live stream for external adapter output.
}

// StageResult records the outcome of running a single stage.
type StageResult struct {
	Name       string        `json:"name"`
	Status     string        `json:"status"` // "ok", "cached", "rendered", "skipped", "failed"
	CacheHit   bool          `json:"cache_hit"`
	PromptFile string        `json:"prompt_file"`
	OutputFile string        `json:"output_file"`
	Duration   time.Duration `json:"duration"`
	Error      string        `json:"error,omitempty"`
}

// RunResult summarizes a full or partial pipeline run.
type RunResult struct {
	RunID       string        `json:"run_id"`
	Task        string        `json:"task"`
	Profile     string        `json:"profile"`
	AdapterName string        `json:"adapter"`
	Model       string        `json:"model,omitempty"`
	RunDir      string        `json:"run_dir"`
	Stages      []StageResult `json:"stages"`
}

// Engine executes declarative AILC stages with intelligence caching and pluggable adapters.
type Engine struct {
	RepoRoot string
	Config   *config.Config
	Store    *cache.Store
}

// LoadManifest reads a stage manifest from .ailc/stages/<name>.yaml.
func LoadManifest(repoRoot, name string) (*config.StageManifest, error) {
	path := filepath.Join(repoRoot, config.DirName, "stages", name+".yaml")
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("load stage %q: %w", name, err)
	}
	var m config.StageManifest
	if err := yaml.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("parse stage %q: %w", name, err)
	}
	if m.Name == "" {
		m.Name = name
	}
	if m.OutputFile == "" {
		m.OutputFile = name + ".md"
	}
	return &m, nil
}

// ListManifests returns all stage manifests found in .ailc/stages/*.yaml.
func ListManifests(repoRoot string) ([]*config.StageManifest, error) {
	dir := filepath.Join(repoRoot, config.DirName, "stages")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []*config.StageManifest
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".yaml") {
			continue
		}
		name := strings.TrimSuffix(e.Name(), ".yaml")
		m, err := LoadManifest(repoRoot, name)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// SelectStages applies profile resolution and --only / --from / --to / --skip slicing.
func SelectStages(base []string, opts RunOptions) ([]string, error) {
	if len(opts.OnlyStages) > 0 {
		return opts.OnlyStages, nil
	}
	stages := append([]string(nil), base...)

	if opts.FromStage != "" {
		idx := indexOf(stages, opts.FromStage)
		if idx < 0 {
			return nil, fmt.Errorf("--from stage %q not found in pipeline %v", opts.FromStage, stages)
		}
		stages = stages[idx:]
	}
	if opts.ToStage != "" {
		idx := indexOf(stages, opts.ToStage)
		if idx < 0 {
			return nil, fmt.Errorf("--to stage %q not found in pipeline %v", opts.ToStage, stages)
		}
		stages = stages[:idx+1]
	}
	if len(opts.SkipStages) > 0 {
		skipSet := make(map[string]bool, len(opts.SkipStages))
		for _, s := range opts.SkipStages {
			skipSet[strings.TrimSpace(s)] = true
		}
		filtered := stages[:0]
		for _, s := range stages {
			if !skipSet[s] {
				filtered = append(filtered, s)
			}
		}
		stages = filtered
	}
	return stages, nil
}

// Run executes the selected lifecycle stages in order.
func (e *Engine) Run(ctx context.Context, opts RunOptions) (*RunResult, error) {
	pipeline, err := e.Config.ResolvePipeline(opts.Profile)
	if err != nil {
		return nil, err
	}
	selected, err := SelectStages(pipeline, opts)
	if err != nil {
		return nil, err
	}
	if len(selected) == 0 {
		return nil, fmt.Errorf("no stages selected to run")
	}

	adapterName := opts.AdapterName
	if adapterName == "" {
		adapterName = e.Config.DefaultAdapter
	}
	adapterCfg, ok := e.Config.Adapters[adapterName]
	if !ok {
		return nil, fmt.Errorf("unknown adapter %q (check .ailc/config.yaml)", adapterName)
	}
	adp, err := adapter.Resolve(adapterName, adapterCfg)
	if err != nil {
		return nil, err
	}
	activeModel := strings.TrimSpace(opts.Model)
	if activeModel == "" {
		activeModel = adapterCfg.ResolvedModel()
	}

	runID := opts.RunID
	if runID == "" {
		if opts.Resume {
			return nil, fmt.Errorf("--resume requires a run ID")
		}
		runID = time.Now().UTC().Format("20060102-150405")
	}
	runDir := filepath.Join(e.RepoRoot, config.DirName, "runs", runID)
	promptsDir := filepath.Join(runDir, "prompts")
	if err := os.MkdirAll(promptsDir, 0o755); err != nil {
		return nil, err
	}

	completedPrev := make(map[string]StageResult)
	if opts.Resume {
		statePath := filepath.Join(runDir, "run.json")
		if b, rerr := os.ReadFile(statePath); rerr == nil {
			var prev RunResult
			if json.Unmarshal(b, &prev) == nil {
				if opts.Task == "" {
					opts.Task = prev.Task
				}
				if opts.Profile == "" {
					opts.Profile = prev.Profile
				}
				for _, sr := range prev.Stages {
					if sr.Status == "ok" || sr.Status == "cached" || sr.Status == "resumed" {
						completedPrev[sr.Name] = sr
					}
				}
			}
		} else {
			return nil, fmt.Errorf("resume run %q: %w", runID, rerr)
		}
		if strings.TrimSpace(opts.Task) == "" {
			return nil, fmt.Errorf("resume run %q: task not found in run.json (pass --task)", runID)
		}
	}

	res := &RunResult{
		RunID:       runID,
		Task:        opts.Task,
		Profile:     opts.Profile,
		AdapterName: adapterName,
		Model:       activeModel,
		RunDir:      runDir,
	}
	saveRunState := func() {
		if b, err := json.MarshalIndent(res, "", "  "); err == nil {
			_ = os.WriteFile(filepath.Join(runDir, "run.json"), b, 0o644)
		}
	}
	defer saveRunState()

	gitState := fingerprint.InspectGit(e.RepoRoot)
	if e.Config.ICM.Enabled && e.Config.ICM.AutoSync && e.Store != nil {
		_, _ = icm.Sync(e.RepoRoot, e.Config, e.Store, opts.NoCache)
	}
	priorOutputs := make(map[string]string)

	for _, stageName := range selected {
		stStart := time.Now()
		manifest, err := LoadManifest(e.RepoRoot, stageName)
		if err != nil {
			return res, err
		}
		if !manifest.IsEnabled() {
			res.Stages = append(res.Stages, StageResult{Name: stageName, Status: "skipped"})
			continue
		}

		outputPath := filepath.Join(runDir, manifest.OutputFile)
		promptPath := filepath.Join(promptsDir, stageName+".md")

		if opts.Resume {
			if _, done := completedPrev[stageName]; done {
				if prevBytes, rerr := os.ReadFile(outputPath); rerr == nil && len(prevBytes) > 0 {
					priorOutputs[stageName] = string(prevBytes)
					res.Stages = append(res.Stages, StageResult{
						Name:       stageName,
						Status:     "resumed",
						CacheHit:   true,
						PromptFile: promptPath,
						OutputFile: outputPath,
						Duration:   time.Since(stStart),
					})
					continue
				}
			}
		}

		promptText, templateHash, err := e.renderStagePrompt(manifest, opts.Task, runID, outputPath, gitState, priorOutputs, opts.NoCache)
		if err != nil {
			res.Stages = append(res.Stages, StageResult{Name: stageName, Status: "failed", Error: err.Error(), Duration: time.Since(stStart)})
			return res, err
		}
		if err := os.WriteFile(promptPath, []byte(promptText), 0o644); err != nil {
			return res, err
		}

		if opts.RenderOnly {
			res.Stages = append(res.Stages, StageResult{
				Name:       stageName,
				Status:     "rendered",
				PromptFile: promptPath,
				OutputFile: outputPath,
				Duration:   time.Since(stStart),
			})
			continue
		}

		// Compute deterministic stage cache key and fingerprint.
		cacheKey := fmt.Sprintf("stage:%s:%s", stageName, fingerprint.HashString(opts.Task)[:12])
		stageFP, err := e.stageFingerprint(manifest, opts.Task, templateHash, gitState, priorOutputs)
		if err != nil {
			return res, err
		}

		useCache := e.Config.Cache.Enabled && manifest.Cache.Enabled && !opts.NoCache && e.Store != nil
		if useCache {
			if _, cachedBytes, hit, err := e.Store.Get(cacheKey, stageFP); err == nil && hit {
				if err := os.WriteFile(outputPath, cachedBytes, 0o644); err != nil {
					return res, err
				}
				priorOutputs[stageName] = string(cachedBytes)
				res.Stages = append(res.Stages, StageResult{
					Name:       stageName,
					Status:     "cached",
					CacheHit:   true,
					PromptFile: promptPath,
					OutputFile: outputPath,
					Duration:   time.Since(stStart),
				})
				continue
			}
		}

		// Execute via Agent CLI adapter.
		if opts.StreamWriter != nil {
			fmt.Fprintf(opts.StreamWriter, "[ailc] stage %s -> adapter %s (model: %s)\n", stageName, adp.Name(), activeModel)
		}
		resp, err := adp.Execute(ctx, adapter.Request{
			WorkDir:     e.RepoRoot,
			RunID:       runID,
			Stage:       stageName,
			Task:        opts.Task,
			Prompt:      promptText,
			PromptFile:  promptPath,
			OutputFile:  outputPath,
			ArtifactDir: runDir,
			Model:       activeModel,
			StreamOut:   opts.StreamWriter,
			StreamErr:   opts.StreamWriter,
		})
		if err != nil {
			res.Stages = append(res.Stages, StageResult{
				Name:       stageName,
				Status:     "failed",
				PromptFile: promptPath,
				OutputFile: outputPath,
				Duration:   time.Since(stStart),
				Error:      err.Error(),
			})
			return res, err
		}

		// If the agent CLI did not directly write OutputFile, capture its stdout into OutputFile.
		outputBytes, readErr := os.ReadFile(outputPath)
		if readErr != nil || len(strings.TrimSpace(string(outputBytes))) == 0 {
			outputBytes = []byte(resp.Output)
			if err := os.WriteFile(outputPath, outputBytes, 0o644); err != nil {
				return res, err
			}
		}

		// Run stage gate checks.
		if err := e.checkGate(manifest, outputPath, outputBytes); err != nil {
			res.Stages = append(res.Stages, StageResult{
				Name:       stageName,
				Status:     "failed",
				PromptFile: promptPath,
				OutputFile: outputPath,
				Duration:   time.Since(stStart),
				Error:      err.Error(),
			})
			return res, err
		}

		priorOutputs[stageName] = string(outputBytes)

		// Store stage output in intelligence cache (skip caching dry-run placeholders).
		if useCache && !resp.DryRun {
			ttl := manifest.Cache.ParsedTTL(e.Config.Cache.ParsedDefaultTTL())
			_, _ = e.Store.Put(cache.PutOptions{
				Key:         cacheKey,
				Kind:        cache.KindStageOutput,
				Format:      "md",
				Fingerprint: stageFP,
				GitSHA:      gitState.HEAD,
				Tags:        []string{"stage", stageName},
				Metadata: map[string]string{
					"stage":   stageName,
					"run_id":  runID,
					"adapter": adapterName,
					"model":   activeModel,
					"author":  fingerprint.GitAuthor(e.RepoRoot),
				},
				TTL:     ttl,
				Content: outputBytes,
			})
		}

		res.Stages = append(res.Stages, StageResult{
			Name:       stageName,
			Status:     "ok",
			PromptFile: promptPath,
			OutputFile: outputPath,
			Duration:   time.Since(stStart),
		})
	}

	return res, nil
}

// RenderSinglePrompt renders a single stage prompt on demand (ideal for running an interactive agent CLI on top of AILC).
func (e *Engine) RenderSinglePrompt(stageName, task string, noCache bool) (string, error) {
	manifest, err := LoadManifest(e.RepoRoot, stageName)
	if err != nil {
		return "", err
	}
	gitState := fingerprint.InspectGit(e.RepoRoot)
	outPath := filepath.Join(e.RepoRoot, config.DirName, "runs", "manual", manifest.OutputFile)
	prompt, _, err := e.renderStagePrompt(manifest, task, "manual", outPath, gitState, map[string]string{}, noCache)
	return prompt, err
}

func (e *Engine) renderStagePrompt(
	manifest *config.StageManifest,
	task, runID, outputPath string,
	gitState fingerprint.GitState,
	priorOutputs map[string]string,
	noCache bool,
) (string, string, error) {
	tmplPath := filepath.Join(e.RepoRoot, config.DirName, manifest.PromptTemplate)
	rawTmpl, err := os.ReadFile(tmplPath)
	if err != nil {
		return "", "", fmt.Errorf("read stage template %s: %w", tmplPath, err)
	}
	templateHash := fingerprint.HashBytes(rawTmpl)

	var repoMap string
	if manifest.Inputs.IncludeRepoMap {
		rm, _, err := intel.GetOrScanRepoMap(
			e.RepoRoot,
			e.Store,
			e.Config.Project.IgnoreDirs,
			e.Config.Cache.ParsedDefaultTTL(),
			noCache,
		)
		if err == nil {
			repoMap = rm
		}
	}

	prior := make(map[string]string)
	for _, ps := range manifest.Inputs.PriorStages {
		if val, ok := priorOutputs[ps]; ok && strings.TrimSpace(val) != "" {
			prior[ps] = val
		}
	}

	cachedIntel, _ := intel.CollectIntel(e.Store, manifest.Inputs.CacheKinds, manifest.Inputs.CacheTags)
	if e.Config.ICM.Enabled && len(manifest.Inputs.IncludeICMLayers) > 0 {
		if icmItems, err := icm.CollectLayers(e.Store, manifest.Inputs.IncludeICMLayers); err == nil && len(icmItems) > 0 {
			cachedIntel = append(icmItems, cachedIntel...)
		}
	}

	pctx := PromptContext{
		Task:           task,
		RunID:          runID,
		Stage:          manifest.Name,
		OutputPath:     outputPath,
		Git:            gitState,
		RepoMap:        repoMap,
		PriorArtifacts: prior,
		CachedIntel:    cachedIntel,
	}

	rendered, err := tmpl.RenderString(manifest.Name, string(rawTmpl), pctx)
	if err != nil {
		return "", "", err
	}
	return rendered, templateHash, nil
}

func (e *Engine) stageFingerprint(
	manifest *config.StageManifest,
	task, templateHash string,
	gitState fingerprint.GitState,
	priorOutputs map[string]string,
) (string, error) {
	parts := []string{
		"stage:" + manifest.Name,
		"task:" + task,
		"tmpl:" + templateHash,
	}
	if manifest.Cache.UseGitSHA {
		parts = append(parts, "git:"+gitState.Key())
	}
	if len(manifest.Cache.KeyGlobs) > 0 {
		h, _, err := fingerprint.HashFiles(e.RepoRoot, manifest.Cache.KeyGlobs, e.Config.Project.IgnoreDirs)
		if err != nil {
			return "", err
		}
		parts = append(parts, "files:"+h)
	}
	for _, ps := range manifest.Inputs.PriorStages {
		if val, ok := priorOutputs[ps]; ok {
			parts = append(parts, "prior:"+ps+":"+fingerprint.HashString(val))
		}
	}
	return fingerprint.Composite(parts...), nil
}

func (e *Engine) checkGate(manifest *config.StageManifest, outputPath string, outputBytes []byte) error {
	if manifest.Gate.RequireOutput && len(strings.TrimSpace(string(outputBytes))) == 0 {
		return fmt.Errorf("gate failed for stage %q: output file %s is empty", manifest.Name, outputPath)
	}
	if cmdStr := strings.TrimSpace(manifest.Gate.CheckCommand); cmdStr != "" {
		cmd := exec.Command("sh", "-c", cmdStr)
		cmd.Dir = e.RepoRoot
		out, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("gate check_command failed for stage %q: %w (%s)", manifest.Name, err, strings.TrimSpace(string(out)))
		}
	}
	return nil
}

func indexOf(slice []string, target string) int {
	for i, s := range slice {
		if s == target {
			return i
		}
	}
	return -1
}
