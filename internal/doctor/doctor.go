package doctor

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/zrmonty/Agent-Intelligence-Lifecycle/internal/cache"
	"github.com/zrmonty/Agent-Intelligence-Lifecycle/internal/config"
	"github.com/zrmonty/Agent-Intelligence-Lifecycle/internal/fingerprint"
)

// CheckResult represents one diagnostic check from `ailc doctor`.
type CheckResult struct {
	Name   string `json:"name"`
	Status string `json:"status"` // "PASS", "WARN", "FAIL"
	Detail string `json:"detail"`
}

// Report aggregates all doctor checks.
type Report struct {
	Checks []CheckResult `json:"checks"`
	Failed int           `json:"failed"`
	Warned int           `json:"warned"`
}

func (r *Report) add(name, status, detail string) {
	r.Checks = append(r.Checks, CheckResult{Name: name, Status: status, Detail: detail})
	switch status {
	case "FAIL":
		r.Failed++
	case "WARN":
		r.Warned++
	}
}

// Run executes workspace, SQLite, git hook, adapter, ICM, and MCP registration checks.
func Run(repoRoot string, cfg *config.Config, store *cache.Store) *Report {
	rep := &Report{}

	// 1. Config & workspace
	rep.add("workspace", "PASS", fmt.Sprintf("root=%s profile=%s adapter=%s", repoRoot, cfg.DefaultProfile, cfg.DefaultAdapter))

	// 2. Git & hooks
	gitState := fingerprint.InspectGit(repoRoot)
	if !gitState.IsRepo {
		rep.add("git", "WARN", "not a git repository (using file-hash invalidation only)")
	} else {
		rep.add("git", "PASS", fmt.Sprintf("branch=%s head=%s dirty=%v", gitState.Branch, gitState.HEAD, gitState.Dirty))
		hooksDir := filepath.Join(repoRoot, ".git", "hooks")
		missing := []string{}
		for _, h := range []string{"post-checkout", "post-merge"} {
			b, err := os.ReadFile(filepath.Join(hooksDir, h))
			if err != nil || !strings.Contains(string(b), "ailc cache invalidate") {
				missing = append(missing, h)
			}
		}
		if len(missing) == 0 {
			rep.add("git-hooks", "PASS", "post-checkout and post-merge hooks installed")
		} else {
			rep.add("git-hooks", "WARN", fmt.Sprintf("missing hooks (%s); run 'ailc hooks install'", strings.Join(missing, ", ")))
		}
	}

	// 3. SQLite integrity & disk usage
	if err := store.IntegrityCheck(); err != nil {
		rep.add("sqlite", "FAIL", err.Error())
	} else {
		st, _ := store.Stats()
		bytes := store.DiskUsageBytes()
		rep.add("sqlite", "PASS", fmt.Sprintf("PRAGMA quick_check ok (entries=%d, disk=%d bytes)", st.TotalEntries, bytes))
	}

	// 4. Default adapter binary check
	adpCfg, ok := cfg.Adapters[cfg.DefaultAdapter]
	if !ok {
		rep.add("adapter", "FAIL", fmt.Sprintf("default adapter %q not defined in config.yaml", cfg.DefaultAdapter))
	} else if adpCfg.Type == "noop" {
		rep.add("adapter", "PASS", fmt.Sprintf("adapter %q (model: %s)", cfg.DefaultAdapter, adpCfg.ResolvedModel()))
	} else if path, err := exec.LookPath(adpCfg.Command); err != nil {
		rep.add("adapter", "WARN", fmt.Sprintf("adapter %q (model: %s) command %q not found on PATH", cfg.DefaultAdapter, adpCfg.ResolvedModel(), adpCfg.Command))
	} else {
		rep.add("adapter", "PASS", fmt.Sprintf("adapter %q (model: %s) -> %s", cfg.DefaultAdapter, adpCfg.ResolvedModel(), path))
	}

	// 5. ICM second brain check
	if cfg.ICM.Enabled {
		icmDir := cfg.ICM.Dir
		if !filepath.IsAbs(icmDir) {
			icmDir = filepath.Join(repoRoot, icmDir)
		}
		if info, err := os.Stat(icmDir); err != nil || !info.IsDir() {
			rep.add("icm", "FAIL", fmt.Sprintf("icm.enabled=true but directory %q does not exist", cfg.ICM.Dir))
		} else {
			rep.add("icm", "PASS", fmt.Sprintf("icm dir=%s (upstreams=%d)", cfg.ICM.Dir, len(cfg.ICM.UpstreamBrains)))
		}
	} else {
		rep.add("icm", "PASS", "disabled")
	}

	// 6. MCP registration check
	if found := findMCPRegistration(repoRoot); len(found) > 0 {
		rep.add("mcp-config", "PASS", "registered in "+strings.Join(found, ", "))
	} else {
		rep.add("mcp-config", "WARN", "no ailc MCP config detected (run 'copilot mcp add ailc -- ailc mcp' or add .mcp.json)")
	}

	return rep
}

func findMCPRegistration(repoRoot string) []string {
	home, _ := os.UserHomeDir()
	candidates := []string{
		filepath.Join(repoRoot, ".mcp.json"),
		filepath.Join(repoRoot, ".github", "mcp.json"),
	}
	if home != "" {
		candidates = append(candidates,
			filepath.Join(home, ".copilot", "mcp-config.json"),
			filepath.Join(home, ".claude.json"),
			filepath.Join(home, ".codex", "config.toml"),
		)
	}
	var found []string
	for _, p := range candidates {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		if strings.Contains(string(b), "ailc") {
			found = append(found, p)
		}
	}
	return found
}
