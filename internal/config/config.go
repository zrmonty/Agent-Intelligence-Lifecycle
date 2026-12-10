package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const (
	DirName             = ".ailc"
	ConfigFileName      = "config.yaml"
	LocalConfigFileName = "config.local.yaml"
)

// Config is the top-level .ailc/config.yaml schema.
type Config struct {
	Version        string                   `yaml:"version"`
	Project        ProjectConfig            `yaml:"project"`
	DefaultProfile string                   `yaml:"default_profile"`
	DefaultAdapter string                   `yaml:"default_adapter"`
	Pipeline       []string                 `yaml:"pipeline"`
	Profiles       map[string]ProfileConfig `yaml:"profiles"`
	Cache          CacheConfig              `yaml:"cache"`
	ICM            ICMConfig                `yaml:"icm,omitempty"`
	Adapters       map[string]AdapterConfig `yaml:"adapters"`
}

// ICMConfig configures the project's Interpreted Context Methodology (ICM) second brain
// and optional read-only upstream brains for cross-project context.
type ICMConfig struct {
	Enabled        bool     `yaml:"enabled"`
	Dir            string   `yaml:"dir,omitempty"`
	AutoSync       bool     `yaml:"auto_sync,omitempty"`
	UpstreamBrains []string `yaml:"upstream_brains,omitempty"`
}

// ResolvedDir returns the absolute path to the project's ICM second-brain directory.
func (i ICMConfig) ResolvedDir(repoRoot string) string {
	dir := i.Dir
	if dir == "" {
		dir = "brain"
	}
	if filepath.IsAbs(dir) {
		return dir
	}
	return filepath.Join(repoRoot, dir)
}

// ProjectConfig holds repository-level settings.
type ProjectConfig struct {
	Name       string   `yaml:"name"`
	IgnoreDirs []string `yaml:"ignore_dirs,omitempty"`
}

// ProfileConfig defines a named subset/ordering of stages for fast expansion or contraction.
type ProfileConfig struct {
	Description string   `yaml:"description"`
	Stages      []string `yaml:"stages"`
}

// CacheConfig controls the intelligence caching layer.
type CacheConfig struct {
	Enabled    bool     `yaml:"enabled"`
	Dir        string   `yaml:"dir"`
	DefaultTTL string   `yaml:"default_ttl"`
	WatchGlobs []string `yaml:"watch_globs,omitempty"`
}

// ParsedDefaultTTL returns DefaultTTL parsed as a time.Duration (0 if unset).
func (c CacheConfig) ParsedDefaultTTL() time.Duration {
	if c.DefaultTTL == "" {
		return 0
	}
	d, err := time.ParseDuration(c.DefaultTTL)
	if err != nil {
		return 0
	}
	return d
}

// AdapterConfig defines how AILC invokes an external agent CLI.
type AdapterConfig struct {
	Type        string            `yaml:"type"`                  // "exec" (default) or "noop"
	Command     string            `yaml:"command"`               // executable name or path
	Model       string            `yaml:"model,omitempty"`       // optional model name (e.g. "claude-sonnet-4.6", "gpt-5.4")
	Args        []string          `yaml:"args,omitempty"`        // Go template strings (e.g., "-p", "{{.Prompt}}")
	PromptMode  string            `yaml:"prompt_mode,omitempty"` // "arg", "file", "stdin" (default: "stdin")
	Env         map[string]string `yaml:"env,omitempty"`
	Timeout     string            `yaml:"timeout,omitempty"` // e.g. "10m"
	Description string            `yaml:"description,omitempty"`
}

// ResolvedModel returns the active model name for this adapter, checking explicit Model config,
// --model / -m flags in Args, adapter/process environment variables, and falling back to "cli-default".
func (a AdapterConfig) ResolvedModel() string {
	if a.Type == "noop" {
		return "none (dry-run)"
	}
	if m := strings.TrimSpace(a.Model); m != "" {
		return m
	}
	for i := 0; i < len(a.Args); i++ {
		arg := strings.TrimSpace(a.Args[i])
		if (arg == "--model" || arg == "-m") && i+1 < len(a.Args) {
			if next := strings.TrimSpace(a.Args[i+1]); next != "" && !strings.HasPrefix(next, "{{") {
				return next
			}
		}
		if strings.HasPrefix(arg, "--model=") {
			if v := strings.TrimSpace(strings.TrimPrefix(arg, "--model=")); v != "" && !strings.HasPrefix(v, "{{") {
				return v
			}
		}
	}
	for _, key := range []string{"AILC_MODEL", "COPILOT_MODEL", "ANTHROPIC_MODEL", "CLAUDE_MODEL", "OPENAI_MODEL"} {
		if v := strings.TrimSpace(a.Env[key]); v != "" {
			return v
		}
		if v := strings.TrimSpace(os.Getenv(key)); v != "" {
			return v
		}
	}
	return "cli-default"
}

// ParsedTimeout returns the adapter timeout (default 10m).
func (a AdapterConfig) ParsedTimeout() time.Duration {
	if a.Timeout == "" {
		return 10 * time.Minute
	}
	d, err := time.ParseDuration(a.Timeout)
	if err != nil || d <= 0 {
		return 10 * time.Minute
	}
	return d
}

// StageManifest is the declarative YAML specification for a single AILC stage (.ailc/stages/<name>.yaml).
type StageManifest struct {
	Name             string           `yaml:"name"`
	Description      string           `yaml:"description"`
	Enabled          *bool            `yaml:"enabled,omitempty"`
	PromptTemplate   string           `yaml:"prompt_template"`
	ArtifactTemplate string           `yaml:"artifact_template,omitempty"`
	OutputFile       string           `yaml:"output_file"`
	Inputs           StageInputs      `yaml:"inputs,omitempty"`
	Cache            StageCachePolicy `yaml:"cache,omitempty"`
	Gate             StageGate        `yaml:"gate,omitempty"`
}

// IsEnabled returns true unless explicitly set to false.
func (s StageManifest) IsEnabled() bool {
	if s.Enabled == nil {
		return true
	}
	return *s.Enabled
}

// StageInputs declares what cached intelligence and upstream stage artifacts are injected into the prompt.
type StageInputs struct {
	IncludeRepoMap   bool     `yaml:"include_repo_map,omitempty"`
	IncludeICMLayers []int    `yaml:"include_icm_layers,omitempty"`
	PriorStages      []string `yaml:"prior_stages,omitempty"`
	CacheKinds       []string `yaml:"cache_kinds,omitempty"`
	CacheTags        []string `yaml:"cache_tags,omitempty"`
}

// StageCachePolicy controls how a stage's output is keyed and cached.
type StageCachePolicy struct {
	Enabled   bool     `yaml:"enabled"`
	TTL       string   `yaml:"ttl,omitempty"`
	KeyGlobs  []string `yaml:"key_globs,omitempty"`
	UseGitSHA bool     `yaml:"use_git_sha,omitempty"`
}

// ParsedTTL returns the stage TTL or fallback.
func (p StageCachePolicy) ParsedTTL(fallback time.Duration) time.Duration {
	if p.TTL == "" {
		return fallback
	}
	d, err := time.ParseDuration(p.TTL)
	if err != nil {
		return fallback
	}
	return d
}

// StageGate defines optional verification checks after a stage completes.
type StageGate struct {
	RequireOutput bool   `yaml:"require_output,omitempty"`
	CheckCommand  string `yaml:"check_command,omitempty"`
}

// Load reads and parses .ailc/config.yaml from repoRoot, then merges optional
// personal overrides from .ailc/config.local.yaml (gitignored) if present.
func Load(repoRoot string) (*Config, error) {
	path := filepath.Join(repoRoot, DirName, ConfigFileName)
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	var cfg Config
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}

	localPath := filepath.Join(repoRoot, DirName, LocalConfigFileName)
	if localData, lerr := os.ReadFile(localPath); lerr == nil {
		var local Config
		if err := yaml.Unmarshal(localData, &local); err != nil {
			return nil, fmt.Errorf("parse %s: %w", localPath, err)
		}
		cfg.mergeLocal(&local)
	}

	cfg.applyDefaults(repoRoot)
	return &cfg, nil
}

func (c *Config) mergeLocal(local *Config) {
	if local == nil {
		return
	}
	if local.DefaultProfile != "" {
		c.DefaultProfile = local.DefaultProfile
	}
	if local.DefaultAdapter != "" {
		c.DefaultAdapter = local.DefaultAdapter
	}
	if len(local.ICM.UpstreamBrains) > 0 {
		c.ICM.UpstreamBrains = append(c.ICM.UpstreamBrains, local.ICM.UpstreamBrains...)
	}
	if local.ICM.Dir != "" {
		c.ICM.Dir = local.ICM.Dir
	}
	if c.Adapters == nil {
		c.Adapters = map[string]AdapterConfig{}
	}
	for name, la := range local.Adapters {
		base, exists := c.Adapters[name]
		if !exists {
			c.Adapters[name] = la
			continue
		}
		if la.Type != "" {
			base.Type = la.Type
		}
		if la.Command != "" {
			base.Command = la.Command
		}
		if la.Model != "" {
			base.Model = la.Model
		}
		if len(la.Args) > 0 {
			base.Args = la.Args
		}
		if la.PromptMode != "" {
			base.PromptMode = la.PromptMode
		}
		if la.Timeout != "" {
			base.Timeout = la.Timeout
		}
		if la.Description != "" {
			base.Description = la.Description
		}
		if len(la.Env) > 0 {
			if base.Env == nil {
				base.Env = map[string]string{}
			}
			for k, v := range la.Env {
				base.Env[k] = v
			}
		}
		c.Adapters[name] = base
	}
}

// Save writes cfg to .ailc/config.yaml under repoRoot.
func Save(repoRoot string, cfg *Config) error {
	path := filepath.Join(repoRoot, DirName, ConfigFileName)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := yaml.Marshal(cfg)
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

// ResolvePipeline returns the ordered list of stages for a profile (or default pipeline if profile is empty).
func (c *Config) ResolvePipeline(profile string) ([]string, error) {
	if profile == "" {
		profile = c.DefaultProfile
	}
	if profile != "" {
		if p, ok := c.Profiles[profile]; ok {
			return append([]string(nil), p.Stages...), nil
		}
		return nil, fmt.Errorf("unknown profile %q", profile)
	}
	return append([]string(nil), c.Pipeline...), nil
}

// CacheDir returns the absolute path to the cache directory.
func (c *Config) CacheDir(repoRoot string) string {
	if filepath.IsAbs(c.Cache.Dir) {
		return c.Cache.Dir
	}
	if c.Cache.Dir == "" {
		return filepath.Join(repoRoot, DirName, "cache")
	}
	return filepath.Join(repoRoot, c.Cache.Dir)
}

func (c *Config) applyDefaults(repoRoot string) {
	if c.Version == "" {
		c.Version = "1"
	}
	if c.Project.Name == "" {
		c.Project.Name = filepath.Base(repoRoot)
	}
	if c.Cache.Dir == "" {
		c.Cache.Dir = filepath.ToSlash(filepath.Join(DirName, "cache"))
	}
	if c.DefaultAdapter == "" {
		c.DefaultAdapter = "dry-run"
	}
	if c.Adapters == nil {
		c.Adapters = map[string]AdapterConfig{}
	}
	if _, ok := c.Adapters["dry-run"]; !ok {
		c.Adapters["dry-run"] = AdapterConfig{
			Type:        "noop",
			Description: "Render prompts and write template artifacts without invoking an external CLI",
		}
	}
}
