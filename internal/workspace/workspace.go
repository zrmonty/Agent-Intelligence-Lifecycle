package workspace

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/zrmonty/Agent-Intelligence-Lifecycle/internal/config"
	"github.com/zrmonty/Agent-Intelligence-Lifecycle/internal/icm"
	"github.com/zrmonty/Agent-Intelligence-Lifecycle/internal/tmpl"
	"github.com/zrmonty/Agent-Intelligence-Lifecycle/templates"
)

// InitOptions configures initializing a .ailc workspace.
type InitOptions struct {
	ProjectName string
	Profile     string
	Adapter     string
	WithICM     bool
	ICMDir      string
	Force       bool
}

// Init scaffolds .ailc/ in repoRoot from embedded templates.
func Init(repoRoot string, opts InitOptions) error {
	ailcDir := filepath.Join(repoRoot, config.DirName)
	cfgPath := filepath.Join(ailcDir, config.ConfigFileName)

	if _, err := os.Stat(cfgPath); err == nil && !opts.Force {
		return fmt.Errorf("%s already exists (use --force to overwrite)", cfgPath)
	}

	dirs := []string{
		filepath.Join(ailcDir, "stages"),
		filepath.Join(ailcDir, "artifacts"),
		filepath.Join(ailcDir, "cache"),
		filepath.Join(ailcDir, "runs"),
	}
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}

	if opts.ProjectName == "" {
		opts.ProjectName = filepath.Base(repoRoot)
	}

	if opts.ICMDir == "" {
		opts.ICMDir = "brain"
	}
	icmEnabledStr := "false"
	if opts.WithICM {
		icmEnabledStr = "true"
	}

	// Render config.yaml
	cfgTmpl, err := templates.FS.ReadFile("config.yaml.tmpl")
	if err != nil {
		return err
	}
	renderedCfg, err := tmpl.RenderString("config.yaml", string(cfgTmpl), map[string]string{
		"ProjectName": opts.ProjectName,
		"Profile":     opts.Profile,
		"Adapter":     opts.Adapter,
		"ICMEnabled":  icmEnabledStr,
		"ICMDir":      opts.ICMDir,
	})
	if err != nil {
		return err
	}
	if err := os.WriteFile(cfgPath, []byte(renderedCfg), 0o644); err != nil {
		return err
	}

	if opts.WithICM {
		targetICM := opts.ICMDir
		if !filepath.IsAbs(targetICM) {
			targetICM = filepath.Join(repoRoot, targetICM)
		}
		if err := icm.Init(targetICM, opts.ProjectName, opts.Force); err != nil {
			return fmt.Errorf("init icm brain: %w", err)
		}
	}

	// Copy embedded stages and artifact templates.
	for _, sub := range []string{"stages", "artifacts"} {
		entries, err := fs.ReadDir(templates.FS, sub)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			src := sub + "/" + e.Name()
			dst := filepath.Join(ailcDir, sub, e.Name())
			if !opts.Force {
				if _, err := os.Stat(dst); err == nil {
					continue
				}
			}
			data, err := templates.FS.ReadFile(src)
			if err != nil {
				return err
			}
			if err := os.WriteFile(dst, data, 0o644); err != nil {
				return err
			}
		}
	}

	// Write .ailc/.gitignore so config & stage templates can be versioned while cache, runs, and personal overrides remain local.
	gitignorePath := filepath.Join(ailcDir, ".gitignore")
	gitignoreContent := "# Local intelligence cache, run artifacts, and personal overrides\ncache/\nruns/\nconfig.local.yaml\n"
	if err := os.WriteFile(gitignorePath, []byte(gitignoreContent), 0o644); err != nil {
		return err
	}

	return nil
}

// FindRoot walks upward from startDir to locate the nearest directory containing .ailc/config.yaml.
func FindRoot(startDir string) (string, error) {
	dir, err := filepath.Abs(startDir)
	if err != nil {
		return "", err
	}
	for {
		cfgPath := filepath.Join(dir, config.DirName, config.ConfigFileName)
		if _, err := os.Stat(cfgPath); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("no %s/%s found (run `ailc init` first)", config.DirName, config.ConfigFileName)
		}
		dir = parent
	}
}

// AddStage scaffolds a new modular stage (manifest + prompt template) and optionally appends it to config.yaml.
func AddStage(repoRoot, name, description string, addToPipeline bool) error {
	name = strings.TrimSpace(strings.ToLower(name))
	if name == "" {
		return fmt.Errorf("stage name is required")
	}

	stagesDir := filepath.Join(repoRoot, config.DirName, "stages")
	yamlPath := filepath.Join(stagesDir, name+".yaml")
	tmplPath := filepath.Join(stagesDir, name+".md.tmpl")

	if _, err := os.Stat(yamlPath); err == nil {
		return fmt.Errorf("stage %q already exists at %s", name, yamlPath)
	}

	yamlSrc, err := templates.FS.ReadFile("artifacts/stage-scaffold.yaml.tmpl")
	if err != nil {
		return err
	}
	mdSrc, err := templates.FS.ReadFile("artifacts/stage-scaffold.md.tmpl")
	if err != nil {
		return err
	}

	data := map[string]string{
		"Name":        name,
		"Description": description,
	}
	renderedYAML, err := tmpl.RenderString("stage-scaffold.yaml", string(yamlSrc), data)
	if err != nil {
		return err
	}
	// Preserve runtime prompt template variables ({{.Task}}, etc.) in the scaffolded .md.tmpl:
	// Replace only the stage name & description header tokens.
	renderedMD := strings.ReplaceAll(string(mdSrc), "{{.Name}}", name)
	if description != "" {
		renderedMD = strings.ReplaceAll(renderedMD, `{{default "Describe what the agent should accomplish in this stage." .Description}}`, description)
	} else {
		renderedMD = strings.ReplaceAll(renderedMD, `{{default "Describe what the agent should accomplish in this stage." .Description}}`, "Describe what the agent should accomplish in this stage.")
	}

	if err := os.WriteFile(yamlPath, []byte(renderedYAML), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(tmplPath, []byte(renderedMD), 0o644); err != nil {
		return err
	}

	if addToPipeline {
		cfg, err := config.Load(repoRoot)
		if err != nil {
			return err
		}
		found := false
		for _, s := range cfg.Pipeline {
			if s == name {
				found = true
				break
			}
		}
		if !found {
			cfg.Pipeline = append(cfg.Pipeline, name)
			if p, ok := cfg.Profiles["full"]; ok {
				p.Stages = append(p.Stages, name)
				cfg.Profiles["full"] = p
			}
			if err := config.Save(repoRoot, cfg); err != nil {
				return err
			}
		}
	}
	return nil
}

// RemoveStage removes a stage from the default pipeline (and optionally deletes its manifest/template files).
func RemoveStage(repoRoot, name string, deleteFiles bool) error {
	cfg, err := config.Load(repoRoot)
	if err != nil {
		return err
	}
	filtered := make([]string, 0, len(cfg.Pipeline))
	for _, s := range cfg.Pipeline {
		if s != name {
			filtered = append(filtered, s)
		}
	}
	cfg.Pipeline = filtered
	for pName, p := range cfg.Profiles {
		ps := make([]string, 0, len(p.Stages))
		for _, s := range p.Stages {
			if s != name {
				ps = append(ps, s)
			}
		}
		p.Stages = ps
		cfg.Profiles[pName] = p
	}
	if err := config.Save(repoRoot, cfg); err != nil {
		return err
	}

	if deleteFiles {
		stagesDir := filepath.Join(repoRoot, config.DirName, "stages")
		_ = os.Remove(filepath.Join(stagesDir, name+".yaml"))
		_ = os.Remove(filepath.Join(stagesDir, name+".md.tmpl"))
	}
	return nil
}

// InstallGitHooks installs lightweight post-checkout and post-merge git hooks that run
// `ailc cache invalidate --stale` automatically when switching branches or pulling changes.
func InstallGitHooks(repoRoot string) ([]string, error) {
	hooksDir := filepath.Join(repoRoot, ".git", "hooks")
	if st, err := os.Stat(hooksDir); err != nil || !st.IsDir() {
		return nil, fmt.Errorf("no .git/hooks directory found at %s (is this a git repo?)", repoRoot)
	}

	const marker = "# ailc-cache-invalidate"
	checkoutSnippet := "\n" + marker + "\nif command -v ailc >/dev/null 2>&1; then\n  ailc cache invalidate --stale >/dev/null 2>&1 || true\nfi\n"
	mergeSnippet := "\n" + marker + "\nif command -v ailc >/dev/null 2>&1; then\n  ailc cache invalidate --stale >/dev/null 2>&1 || true\n  if [ -f \".ailc/seed/cache-seed.json\" ]; then\n    ailc cache import >/dev/null 2>&1 || true\n  fi\nfi\n"

	var installed []string
	for _, hookName := range []string{"post-checkout", "post-merge"} {
		snippet := checkoutSnippet
		if hookName == "post-merge" {
			snippet = mergeSnippet
		}
		hookPath := filepath.Join(hooksDir, hookName)
		existing, err := os.ReadFile(hookPath)
		if err == nil {
			if strings.Contains(string(existing), marker) {
				installed = append(installed, hookName+" (already installed)")
				continue
			}
			updated := string(existing) + snippet
			if err := os.WriteFile(hookPath, []byte(updated), 0o755); err != nil {
				return installed, err
			}
		} else {
			content := "#!/usr/bin/env sh\n" + snippet
			if err := os.WriteFile(hookPath, []byte(content), 0o755); err != nil {
				return installed, err
			}
		}
		installed = append(installed, hookName)
	}
	return installed, nil
}
