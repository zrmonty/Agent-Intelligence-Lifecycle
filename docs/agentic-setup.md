# Agentic Setup Guide

This guide is written for AI coding agents (GitHub Copilot CLI, Claude Code, Codex CLI, or similar) setting up `ailc` on a user's machine and repository. Follow the steps in order and verify each step before moving to the next.

## Guardrails

- Never use `sudo` and never write binaries to `/usr/local/bin`.
- Never strip Go symbols (`-ldflags="-s -w"`) or pack binaries with UPX.
- Never overwrite an existing ICM second brain (`CLAUDE.md`, `CONTEXT.md`, `brain/`, or `second-brain/`). Always check before running `--with-icm` or `ailc icm init`.
- Never commit `.ailc/cache/` or `.ailc/runs/` to git.
- Ask the user before guessing if their preferred adapter or existing ICM directory is unclear.

## Step 1: Preflight check

Run these checks to confirm the environment is ready:

```bash
go version
git --version
go env GOPATH GOBIN
which copilot claude codex || true
```

Check:
- `go` and `git` must be present. If `go` is missing, stop and ask the user to install Go.
- Note which agent CLI is installed (`copilot`, `claude`, `codex`) so you can pick the right default adapter in Step 4 and MCP registration in Step 6.

## Step 2: Build and install `ailc`

From the repository root (`Agent-Intelligence-Lifecycle`):

```bash
CGO_ENABLED=0 go test ./...
CGO_ENABLED=0 go install ./cmd/ailc
```

Verify the binary resolves and runs:

```bash
AILC_BIN="$(go env GOBIN)"
if [ -z "$AILC_BIN" ]; then
  AILC_BIN="$(go env GOPATH)/bin"
fi
"$AILC_BIN/ailc" help
```

Notes:
- If `ailc` is not on the user's `PATH`, tell them to add `export PATH="$PATH:$AILC_BIN"` to their shell profile (`~/.bashrc` or `~/.zshrc`).
- If endpoint security blocks executing binaries from `~/go/bin`, build locally inside the repo with `CGO_ENABLED=0 go build -o bin/ailc ./cmd/ailc` and use that absolute path instead.

## Step 3: Inspect the target repository

Switch to the target project root and check what already exists:

```bash
cd /path/to/target-repo
ls -la
test -f .ailc/config.yaml && echo "AILC_EXISTS" || echo "AILC_NEW"
```

Look for an existing ICM second brain before initializing:
- Root-level `CLAUDE.md` + `CONTEXT.md` + `_reference/`
- A `brain/` or `second-brain/` directory

## Step 4: Initialize `.ailc/`

Pick the branch that matches Step 3 (replace `<adapter>` with `copilot`, `claude`, `codex`, or `dry-run`):

### Case A: No existing ICM second brain

```bash
ailc init --profile full --adapter <adapter> --with-icm --icm-dir brain
```

### Case B: Existing ICM second brain found

Do not pass `--with-icm` (avoid overwriting existing brain files):

```bash
ailc init --profile full --adapter <adapter>
```

Then edit `.ailc/config.yaml` and point the `icm:` section at the existing directory (for example `.` or `second-brain`):

```yaml
icm:
  enabled: true
  dir: "second-brain"
  auto_sync: true
  upstream_brains: []
```

If `.ailc/config.yaml` already existed, skip `ailc init` unless the user explicitly asks to reset it with `--force`.

## Step 5: Warm the SQLite cache and install git hooks

SQLite (`.ailc/cache/index.db`) initializes automatically on the first cache command. No database server or manual schema setup is needed.

```bash
ailc intel scan
ailc icm sync   # run if icm.enabled is true
ailc hooks install
ailc status
```

Verify from `ailc status` output:
- `Workspace` points to the target repo root.
- `Cache` shows `enabled=true` and `entries > 0`.
- `.ailc/cache/index.db` exists on disk.

## Step 6: Wire `ailc mcp` into the agent CLI

Once registered, the agent CLI automatically starts `ailc mcp` as a local stdio child process when a session opens and shuts it down when the session exits. There is no background daemon to run or manage.

Scope note: `ailc mcp` walks upward from the current working directory looking for `.ailc/config.yaml`. If you register it globally, it still starts cleanly outside AILC repositories and tells the agent to run `ailc init` if a tool is called before the repo is initialized. If you prefer the server not to launch at all in non-AILC repositories, use a repo-scoped `.mcp.json` (or `.github/mcp.json`).

Use `ailc` if it is on the default `PATH`, or the full absolute path (`$AILC_BIN/ailc`) if the host CLI does not inherit `~/go/bin`.

### GitHub Copilot CLI

```bash
copilot mcp add ailc -- ailc mcp
copilot mcp get ailc
```

Or create a repo-scoped `.mcp.json` (or `.github/mcp.json`):

```json
{
  "mcpServers": {
    "ailc": {
      "type": "local",
      "command": "ailc",
      "args": ["mcp"]
    }
  }
}
```

### Claude Code

```bash
claude mcp add ailc -- ailc mcp
# Or project-scoped:
claude mcp add -s project ailc -- ailc mcp
```

### OpenAI Codex CLI

Add to `~/.codex/config.toml`:

```toml
[mcp_servers.ailc]
command = "ailc"
args = ["mcp"]
```

## Step 7: End-to-end verification

Run these three checks before finishing:

```bash
# 1. Confirm SQLite stats and FTS5 lookup work
ailc cache stats
ailc cache lookup "architecture" --limit 3

# 2. Confirm prompt rendering and stage cache work without calling an external model
ailc run --task "Setup verification dry run" --adapter dry-run --only discover

# 3. Confirm cache and runs are ignored by git
git status -sb
```

Verify:
- `ailc cache stats` returns valid JSON with `total_entries > 0`.
- `ailc run ... --adapter dry-run --only discover` succeeds and writes `.ailc/runs/<run-id>/prompts/discover.md`.
- `git status -sb` does not list `.ailc/cache/` or `.ailc/runs/` as untracked files.

## Step 8: Report back to the user

Summarize these five items for the user:
1. Binary path (`which ailc` or full path) and whether `PATH` needs updating.
2. Target workspace root, active profile, and default adapter.
3. ICM status (newly created `brain/` or wired to existing directory) and synced entry count.
4. Git hooks installed (`post-checkout`, `post-merge`).
5. MCP registration status for their agent CLI and which files in `.ailc/` are ready to commit.
