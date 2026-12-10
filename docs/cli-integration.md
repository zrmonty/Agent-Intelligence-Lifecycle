# Integrating Agent CLIs with AILC

`ailc` does not lock you into one agent CLI. You can use it in three ways with GitHub Copilot CLI, Claude Code, Codex CLI, or any custom CLI wrapper:

1. **AILC drives your CLI (`ailc run --adapter <name>`):** `ailc` checks the L1 cache first, renders the stage prompt with cached repo/ICM context, spawns your agent CLI only on a cache miss, and caches the result.
2. **Your CLI drives AILC over MCP (`ailc mcp`):** You stay inside an interactive Copilot or Claude session, and the agent calls `ailc`'s five local stdio MCP tools (`lookup`, `get_context_pack`, `store_decision`, `run_skill`, `cache_stats`) whenever it needs cached knowledge.
3. **Plain CLI overlay:** Run `ailc cache lookup`, `ailc intel pack --layers 0,1,4`, or `ailc stage render` directly in your terminal and pipe or paste the output into any tool.

Before wiring an MCP server, make sure `ailc` is on your `PATH` (or use the full absolute path to the binary, such as `/home/<you>/go/bin/ailc`, if your shell startup files are not loaded by the host process).

Once registered, your agent CLI automatically starts `ailc mcp` as a local stdio child process whenever a session starts and stops it when the session exits. No background service is needed. Because `ailc mcp` walks upward looking for `.ailc/config.yaml`, a global registration still starts cleanly outside AILC repos and returns a prompt to run `ailc init` if a tool is called in an uninitialized folder. Use a repo-scoped `.mcp.json` (or `.github/mcp.json`) if you only want it active in AILC repos.

## GitHub Copilot CLI

### Option 1: Interactive sessions via MCP

Add `ailc` to your user-level Copilot CLI config (`~/.copilot/mcp-config.json`):

```bash
copilot mcp add ailc -- ailc mcp
```

Verify it is registered:

```bash
copilot mcp list
copilot mcp get ailc
```

If you want to commit the MCP config per repository instead of globally, create `.mcp.json` or `.github/mcp.json` in the repo root:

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

You can also attach it for a single session without editing config files:

```bash
copilot --additional-mcp-config @.mcp.json
```

Inside an interactive Copilot CLI session, run `/mcp list` to confirm the server is active. If Copilot sandboxing blocks `ailc mcp` from writing to `.ailc/cache/index.db`, set `"sandbox": {"sandboxMcpServers": false}` in `~/.copilot/settings.json` (if your org policy allows it).

### Option 2: Pipeline orchestration (`ailc run`)

`ailc init` writes a default `copilot` adapter into `.ailc/config.yaml`:

```yaml
adapters:
  copilot:
    type: exec
    command: "copilot"
    prompt_mode: "arg"
    args:
      - "-p"
      - "{{.Prompt}}"
    timeout: "15m"
    description: "GitHub Copilot CLI"
```

Run any stage or profile through it:

```bash
ailc run --task "Add retry middleware" --adapter copilot
ailc run --task "Fix nil panic" --profile quick-fix --adapter copilot
```

You can customize `args` in `.ailc/config.yaml` to pass extra Copilot CLI flags (for example `--model` or permission flags for unattended runs).

### Recommended instructions for Copilot

Add a short block to `.github/copilot-instructions.md` so Copilot checks the cache before rescanning the repo:

```markdown
## AILC Intelligence Cache
This repository uses `ailc` via MCP. Before scanning the repo or re-deriving past decisions:
- Call `lookup` with relevant keywords to check cached decisions and research.
- Call `get_context_pack` with layers `0,1` for project context and routing.
- Call `run_skill` when a cached L3 script already exists for the task.
- Call `store_decision` (with `pin: true`) when we lock in a durable architectural decision.
```

## Claude Code

### Option 1: Interactive sessions via MCP

Register `ailc` with Claude Code from your repo root:

```bash
# User-level registration
claude mcp add ailc -- ailc mcp

# Or project-scoped (.mcp.json in the repo root)
claude mcp add -s project ailc -- ailc mcp
```

Or write `.mcp.json` directly in the repository root:

```json
{
  "mcpServers": {
    "ailc": {
      "type": "stdio",
      "command": "ailc",
      "args": ["mcp"]
    }
  }
}
```

Verify with `claude mcp list` or `/mcp` inside a Claude Code session.

### Option 2: Pipeline orchestration (`ailc run`)

`ailc init` includes a default `claude` adapter in `.ailc/config.yaml`:

```yaml
adapters:
  claude:
    type: exec
    command: "claude"
    prompt_mode: "arg"
    args:
      - "-p"
      - "{{.Prompt}}"
    timeout: "15m"
    description: "Claude Code CLI"
```

Run the pipeline with Claude:

```bash
ailc run --task "Implement webhook verification" --adapter claude
```

For unattended runs where Claude needs specific tools or a pinned model, add those flags to `adapters.claude.args` in `.ailc/config.yaml` (for example `"--model"`, `"--allowedTools"`).

### Recommended instructions for Claude

If you use `CLAUDE.md` (or `brain/CLAUDE.md`), add the same guidance:

```markdown
## AILC Intelligence Cache
Before reading large parts of the repo, call the `ailc` MCP tools:
- `lookup` for cached decisions, gotchas, and prior research
- `get_context_pack` for ICM layers 0 and 1 plus the repo map
- `run_skill` for cached deterministic scripts
- `store_decision` to pin new architectural decisions
```

## OpenAI Codex CLI

### Pipeline orchestration (`ailc run`)

`ailc init` includes a default `codex` adapter in `.ailc/config.yaml`:

```yaml
adapters:
  codex:
    type: exec
    command: "codex"
    prompt_mode: "arg"
    args:
      - "exec"
      - "{{.Prompt}}"
    timeout: "15m"
    description: "OpenAI Codex CLI"
```

Run with:

```bash
ailc run --task "Refactor cache eviction" --adapter codex
```

### Interactive sessions via MCP

Add an MCP server block to `~/.codex/config.toml`:

```toml
[mcp_servers.ailc]
command = "ailc"
args = ["mcp"]
```

## Integrating any custom CLI

Any command-line tool that accepts a prompt via CLI argument, file path, or stdin works as an `exec` adapter in `.ailc/config.yaml`.

### Stdin mode (pipes the rendered prompt to stdin)

```yaml
adapters:
  my-stdin-agent:
    type: exec
    command: "my-agent"
    prompt_mode: "stdin"
    timeout: "10m"
```

### File mode (passes the saved prompt file path)

```yaml
adapters:
  my-file-agent:
    type: exec
    command: "my-agent"
    prompt_mode: "file"
    args:
      - "--prompt-file"
      - "{{.PromptFile}}"
      - "--output"
      - "{{.OutputFile}}"
    env:
      MY_AGENT_NON_INTERACTIVE: "1"
    timeout: "15m"
```

Template variables available in `args`: `{{.WorkDir}}`, `{{.RunID}}`, `{{.Stage}}`, `{{.Task}}`, `{{.Prompt}}`, `{{.PromptFile}}`, `{{.OutputFile}}`, and `{{.ArtifactDir}}`.

Environment variables injected into every `exec` adapter process: `AILC_RUN_ID`, `AILC_STAGE`, `AILC_PROMPT_FILE`, `AILC_OUTPUT_FILE`, and `AILC_ARTIFACT_DIR`.

## What the MCP server exposes

When an agent CLI starts `ailc mcp`, it discovers the nearest `.ailc/config.yaml` walking upward from the current working directory and exposes five tools over JSON-RPC 2.0 stdio:

| Tool | Purpose |
| --- | --- |
| `lookup` | L2 full-text BM25 search across cached entries (filters out expired or dep-drifted rows) |
| `get_context_pack` | Assembles the cached repo map, requested ICM layers, and tagged decisions/research |
| `store_decision` | Writes a decision or research entry into SQLite + disk (defaults to `pin: true`) |
| `run_skill` | Executes a cached L3 `.sh`/`.py` skill locally with arguments |
| `cache_stats` | Returns entry counts, hit totals, and byte size by kind |
