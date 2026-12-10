package skill

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/zrmonty/Agent-Intelligence-Lifecycle/internal/adapter"
	"github.com/zrmonty/Agent-Intelligence-Lifecycle/internal/cache"
	"github.com/zrmonty/Agent-Intelligence-Lifecycle/internal/config"
	"github.com/zrmonty/Agent-Intelligence-Lifecycle/internal/fingerprint"
)

// SaveOptions configures storing an L3 parameterized executable skill.
type SaveOptions struct {
	Name        string
	Description string
	Format      string // "sh" (default) or "py"
	Tags        []string
	Script      []byte
	GitSHA      string
}

// RunOptions configures executing a cached L3 skill.
type RunOptions struct {
	Name        string
	Args        []string
	SelfHeal    bool
	AdapterName string
	Timeout     time.Duration
}

// RunResult captures the output of an L3 skill execution.
type RunResult struct {
	Name     string        `json:"name"`
	Stdout   string        `json:"stdout"`
	Stderr   string        `json:"stderr"`
	ExitCode int           `json:"exit_code"`
	Healed   bool          `json:"healed"`
	Duration time.Duration `json:"duration"`
}

// Key returns the canonical cache key for a skill name.
func Key(name string) string {
	name = strings.TrimSpace(strings.ToLower(name))
	if strings.HasPrefix(name, "skill:") {
		return name
	}
	return "skill:" + name
}

// Save stores an executable L3 skill in the intelligence cache.
func Save(store *cache.Store, opts SaveOptions) (*cache.Entry, error) {
	name := strings.TrimSpace(strings.ToLower(opts.Name))
	if name == "" {
		return nil, fmt.Errorf("skill name is required")
	}
	format := strings.ToLower(strings.TrimSpace(opts.Format))
	if format == "" {
		format = "sh"
	}
	body := opts.Script
	if format == "sh" && !bytes.HasPrefix(bytes.TrimSpace(body), []byte("#!")) {
		body = append([]byte("#!/usr/bin/env bash\nset -euo pipefail\n\n"), body...)
	}

	tags := append([]string{"skill", "l3"}, opts.Tags...)
	meta := map[string]string{
		"name":        name,
		"description": opts.Description,
	}
	return store.Put(cache.PutOptions{
		Key:         Key(name),
		Kind:        cache.KindSkill,
		Format:      format,
		Fingerprint: fingerprint.Composite("skill", name, fingerprint.HashBytes(body)),
		GitSHA:      opts.GitSHA,
		Pinned:      true,
		Tags:        tags,
		Metadata:    meta,
		Content:     body,
		Executable:  true,
	})
}

// List returns all cached L3 skills.
func List(store *cache.Store) ([]cache.Entry, error) {
	return store.List(cache.ListFilter{Kind: cache.KindSkill})
}

// Run executes a cached L3 skill locally (~0 token cost). If the script exits non-zero and
// SelfHeal is true, it falls back to the configured agent CLI adapter with the stderr trace,
// updates the cached script, and retries once.
func Run(ctx context.Context, store *cache.Store, cfg *config.Config, repoRoot string, opts RunOptions) (*RunResult, error) {
	start := time.Now()
	entry, scriptBytes, hit, err := store.Get(Key(opts.Name), "")
	if err != nil {
		return nil, err
	}
	if !hit {
		store.RecordMetric("l3", false, 0)
		return nil, fmt.Errorf("skill %q not found in cache (add one with `ailc skill add %s --file ...`)", opts.Name, opts.Name)
	}

	scriptPath := store.ArtifactFullPath(entry)
	_ = os.Chmod(scriptPath, 0o755)

	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 2 * time.Minute
	}

	stdout, stderr, exitCode, execErr := execScript(ctx, scriptPath, entry.Format, repoRoot, opts.Args, timeout)
	if exitCode == 0 && execErr == nil {
		store.RecordMetric("l3", true, int64(len(stdout)+len(scriptBytes)))
		return &RunResult{
			Name:     opts.Name,
			Stdout:   stdout,
			Stderr:   stderr,
			ExitCode: 0,
			Duration: time.Since(start),
		}, nil
	}

	if !opts.SelfHeal || cfg == nil {
		return &RunResult{
			Name:     opts.Name,
			Stdout:   stdout,
			Stderr:   stderr,
			ExitCode: exitCode,
			Duration: time.Since(start),
		}, fmt.Errorf("skill %q exited with status %d: %s", opts.Name, exitCode, strings.TrimSpace(stderr))
	}

	// Self-heal via the configured agent CLI adapter.
	adapterName := opts.AdapterName
	if adapterName == "" {
		adapterName = cfg.DefaultAdapter
	}
	adpCfg, ok := cfg.Adapters[adapterName]
	if !ok {
		return nil, fmt.Errorf("self-heal failed: unknown adapter %q", adapterName)
	}
	adp, err := adapter.Resolve(adapterName, adpCfg)
	if err != nil {
		return nil, err
	}

	healPrompt := fmt.Sprintf(
		"Repair this cached L3 skill script so it succeeds.\n\nSkill: %s\nArgs: %v\nExit Code: %d\nStderr:\n```\n%s\n```\n\nCurrent Script:\n```%s\n%s\n```\n\nReturn ONLY the repaired executable script inside a single fenced code block.",
		opts.Name, opts.Args, exitCode, stderr, entry.Format, string(scriptBytes),
	)

	resp, err := adp.Execute(ctx, adapter.Request{
		WorkDir: repoRoot,
		RunID:   "heal-" + time.Now().UTC().Format("20060102-150405"),
		Stage:   "skill-heal",
		Task:    "Repair skill " + opts.Name,
		Prompt:  healPrompt,
	})
	if err != nil {
		return nil, fmt.Errorf("self-heal adapter %q failed: %w", adapterName, err)
	}
	if resp.DryRun {
		return &RunResult{
			Name:     opts.Name,
			Stdout:   stdout,
			Stderr:   stderr,
			ExitCode: exitCode,
			Duration: time.Since(start),
		}, fmt.Errorf("skill %q failed (exit %d) and adapter %q is dry-run; specify a real --adapter to self-heal", opts.Name, exitCode, adapterName)
	}

	repaired := extractCodeBlock(resp.Output)
	if strings.TrimSpace(repaired) == "" {
		return nil, fmt.Errorf("self-heal adapter returned empty script")
	}

	updatedEntry, err := Save(store, SaveOptions{
		Name:        opts.Name,
		Description: entry.Metadata["description"],
		Format:      entry.Format,
		Tags:        entry.Tags,
		Script:      []byte(repaired),
		GitSHA:      fingerprint.InspectGit(repoRoot).HEAD,
	})
	if err != nil {
		return nil, err
	}

	// Retry the repaired script once.
	stdout2, stderr2, exitCode2, execErr2 := execScript(ctx, store.ArtifactFullPath(updatedEntry), updatedEntry.Format, repoRoot, opts.Args, timeout)
	res := &RunResult{
		Name:     opts.Name,
		Stdout:   stdout2,
		Stderr:   stderr2,
		ExitCode: exitCode2,
		Healed:   true,
		Duration: time.Since(start),
	}
	if exitCode2 != 0 || execErr2 != nil {
		return res, fmt.Errorf("repaired skill %q still failed (exit %d): %s", opts.Name, exitCode2, strings.TrimSpace(stderr2))
	}
	return res, nil
}

func execScript(ctx context.Context, scriptPath, format, workDir string, args []string, timeout time.Duration) (string, string, int, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var cmd *exec.Cmd
	switch format {
	case "py":
		cmd = exec.CommandContext(ctx, "python3", append([]string{scriptPath}, args...)...)
	default:
		cmd = exec.CommandContext(ctx, scriptPath, args...)
	}
	cmd.Dir = workDir
	cmd.Env = append(os.Environ(),
		"AILC_REPO_ROOT="+workDir,
		"AILC_SKILL_PATH="+filepath.Clean(scriptPath),
	)

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	exitCode := 0
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			exitCode = exitErr.ExitCode()
		} else {
			return stdout.String(), stderr.String(), -1, err
		}
	}
	return stdout.String(), stderr.String(), exitCode, nil
}

func extractCodeBlock(s string) string {
	idx := strings.Index(s, "```")
	if idx < 0 {
		return strings.TrimSpace(s)
	}
	rest := s[idx+3:]
	if nl := strings.IndexByte(rest, '\n'); nl >= 0 {
		rest = rest[nl+1:]
	}
	if end := strings.Index(rest, "```"); end >= 0 {
		return strings.TrimSpace(rest[:end])
	}
	return strings.TrimSpace(rest)
}
