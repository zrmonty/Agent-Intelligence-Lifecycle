# AILC

I built `ailc` so I can run any agent CLI on top of a repeatable development lifecycle without burning tokens rediscovering the same repo and decisions on every session.

It is a single Go binary with zero CGO dependencies. Each project gets a `.ailc/` folder for its pipeline config, stage templates, and a local intelligence cache backed by SQLite (WAL + FTS5) and plain Markdown, JSON, and script artifacts on disk.

> **Using an AI agent to set this up?** Point your agent to [docs/agentic-setup.md](docs/agentic-setup.md) for a step-by-step setup and verification runbook.

## Install

### Prerequisites

**Required (to build from source):**
- **Go** (`go.mod` currently specifies `go 1.27.4` and uses standard Go toolchain resolution)
- **Git** on your `PATH` (for cloning, repo fingerprinting, and `ailc hooks install`)
- **Write access to `~/go/bin`** (or a custom `GOBIN` or local `./bin/ailc`) and that directory on your `PATH`

**Optional (depending on how you use `ailc`):**
- **An Agent CLI** on your `PATH` (`copilot`, `claude`, `codex`, or custom) for `ailc run`, `ailc distill`, `ailc mcp`, or `--heal`
- **`bash` or `python3`** if you run `.sh` or `.py` L3 skills (`ailc skill run`)
- **`make`** (optional because `CGO_ENABLED=0 go install ./cmd/ailc` works directly without it)

**Not required:**
- No C compiler (`gcc` or `clang`), no CGO, no system SQLite install, no Docker, no `sudo`, and no background daemons. SQLite (`modernc.org/sqlite`) is compiled directly into the binary and `.ailc/cache/index.db` initializes automatically on first use.

### Option 1: Install onto your PATH (recommended)

Install directly from the public module path:

```bash
CGO_ENABLED=0 go install github.com/zrmonty/Agent-Intelligence-Lifecycle/cmd/ailc@latest
```

Or clone and install from source:

```bash
git clone https://github.com/zrmonty/Agent-Intelligence-Lifecycle.git
cd Agent-Intelligence-Lifecycle
make install
```

If `make` is not installed on your machine, run the Go command directly from the repo root:

```bash
CGO_ENABLED=0 go install ./cmd/ailc
```

`make install` runs `CGO_ENABLED=0 go install ./cmd/ailc`, which builds from local source with full Go symbols (no symbol stripping, no UPX, no `sudo`, no `/usr/local/bin` writes, and no download scripts) and places the binary at `$(go env GOPATH)/bin/ailc` (usually `~/go/bin/ailc`). Make sure that directory is on your `PATH`:

```bash
export PATH="$PATH:$(go env GOPATH)/bin"
ailc help
```

If your workstation endpoint security (such as CrowdStrike Falcon) restricts running newly built binaries from `~/go/bin`, install into an allowed dev directory with `GOBIN=/path/to/allowed/bin make install` or use Option 2 below.

### Option 2: Build a local binary

```bash
make build
# or without make:
CGO_ENABLED=0 go build -o bin/ailc ./cmd/ailc

./bin/ailc help
```

### Verify the install

```bash
CGO_ENABLED=0 go test ./...
ailc help
```

## Step-by-step: starting a new project

1. **Create the repository.**
   ```bash
   mkdir my-project && cd my-project
   git init
   ```

2. **Initialize AILC and an ICM second brain.**
   ```bash
   ailc init --profile full --adapter copilot --with-icm --icm-dir brain
   ```
   This creates `.ailc/config.yaml`, the six default stage manifests and prompt templates under `.ailc/stages/`, `.ailc/.gitignore` (which ignores `cache/` and `runs/`), and a layered ICM second brain under `brain/`.

3. **Fill in Layer 0 and Layer 1 context.**
   Edit `brain/CLAUDE.md` (project summary, rules, evidence tags) and `brain/CONTEXT.md` (routing table and where things live). If you have shared org or platform brains on disk, add their paths under `icm.upstream_brains` in `.ailc/config.yaml`.

4. **Warm the intelligence cache and install git hooks.**
   ```bash
   ailc intel scan
   ailc icm sync
   ailc hooks install
   ```
   `ailc hooks install` adds `post-checkout` and `post-merge` hooks so stale cache entries clear automatically when you switch branches or pull.

5. **Run a dry run first to check your prompts.**
   ```bash
   ailc run --task "Build initial API skeleton" --adapter dry-run
   ```
   Inspect the generated prompts under `.ailc/runs/<run-id>/prompts/`.

6. **Run with your agent CLI.**
   ```bash
   ailc run --task "Build initial API skeleton" --adapter copilot
   ```
   Switch `--adapter` to `claude`, `codex`, or any custom command defined in `.ailc/config.yaml`.

## Step-by-step: adding AILC to an existing project

1. **Initialize `.ailc/` at the repo root.**
   ```bash
   cd /path/to/existing-repo
   ailc init --profile full --adapter copilot
   ```

2. **Connect an existing ICM second brain (optional).**
   If the repo already has an ICM folder (for example at `.` or `second-brain/`), do not run `ailc icm init` with `--force`. Instead, point `.ailc/config.yaml` at the existing directory:
   ```yaml
   icm:
     enabled: true
     dir: "." # or "second-brain"
     auto_sync: true
     upstream_brains:
       - "/path/to/shared-org-brain"
   ```
   If the repo does not have an ICM brain yet and you want one, run `ailc icm init --dir brain`.

3. **Warm the cache and wire git hooks.**
   ```bash
   ailc intel scan
   ailc icm sync
   ailc hooks install
   ```

4. **Seed any evergreen decisions you already know.**
   ```bash
   ailc cache put --key decision:db-pooling --kind decision --tags db --pin \
     --content "Use transaction pooling for read replicas."
   ```
   Pinned entries survive `ailc cache invalidate --stale` and `ailc cache prune`.

5. **Commit the shared AILC config.**
   Commit `.ailc/config.yaml`, `.ailc/stages/`, and `.ailc/.gitignore`. Keep `.ailc/cache/` and `.ailc/runs/` local.

6. **Use AILC however fits the task.**
   - Full orchestrated run: `ailc run --task "Add retry middleware" --adapter copilot`
   - Contracted run for small fixes: `ailc run --task "Fix nil panic" --profile quick-fix`
   - Slice a single run: `ailc run --task "Design auth flow" --from discover --to plan`
   - Stay in an interactive CLI session and pull cached context on demand:
     ```bash
     ailc cache lookup "db pooling"
     ailc intel pack --layers 0,1,4
     ailc stage render discover --task "Refactor billing"
     ```

## Connecting your agent CLI over MCP

Instead of piping context manually, run `ailc mcp` as a local stdio MCP server from inside your project repo. Any MCP-capable agent CLI (GitHub Copilot CLI, Claude Code, Codex CLI) can then call `lookup`, `get_context_pack`, `store_decision`, `run_skill`, and `cache_stats` directly.

Quick setup:

```bash
# GitHub Copilot CLI (writes to ~/.copilot/mcp-config.json)
copilot mcp add ailc -- ailc mcp

# Claude Code (writes to user config, or add -s project for .mcp.json)
claude mcp add ailc -- ailc mcp
```

See [CLI Integration Guide](docs/cli-integration.md) for per-repo `.mcp.json` / `.github/mcp.json` configs, Codex setup, custom `exec` adapters, and recommended `CLAUDE.md` / `copilot-instructions.md` snippets.

## Docs

- [Agentic Setup Guide](docs/agentic-setup.md) gives AI coding agents a deterministic step-by-step setup and verification runbook.
- [CLI Integration Guide](docs/cli-integration.md) covers GitHub Copilot CLI, Claude Code, Codex CLI, and custom CLI adapters (both MCP and `ailc run`).
- [Architecture & Deep Dive](docs/architecture.md) covers internal architecture, tiered caching (L1/L2/L3), invalidation, expected latency, storage sizing, and extension points.
- [Command Reference](docs/commands.md) covers every CLI subcommand and flag.

## License

[MIT](LICENSE)
