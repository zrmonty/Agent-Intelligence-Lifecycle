# Architecture & Deep Dive

This document covers how `ailc` works under the hood, how the tiered intelligence cache is structured and invalidated, what latency and disk usage to expect, and how to extend it.

## System overview

`ailc` sits between your repository and your agent CLI. You can drive it from the terminal (`ailc run`, `ailc cache lookup`, `ailc skill run`) or let your agent CLI query it directly over stdio MCP (`ailc mcp`).

```text
                    +-------------------------------+
                    |   CLI (internal/cli)          |
                    |   MCP Server (internal/mcp)   |
                    +---------------+---------------+
                                    |
         +--------------------------+--------------------------+
         |                          |                          |
         v                          v                          v
+------------------+     +--------------------+     +--------------------+
| Stage Engine     |     | Intel & ICM Sync   |     | L3 Skills & Distill|
| (internal/stage) |     | (intel + icm)      |     | (skill + distill)  |
+--------+---------+     +---------+----------+     +---------+----------+
         |                         |                          |
         +-------------------------+--------------------------+
                                   |
                                   v
                +-------------------------------------+
                | Hybrid Intelligence Cache           |
                | (internal/cache + fingerprint)      |
                |                                     |
                |  .ailc/cache/index.db               |
                |    - entries (L1 fingerprint, TTL)  |
                |    - entry_tags (layer/kind filter) |
                |    - entries_fts (L2 FTS5 + BM25)   |
                |                                     |
                |  .ailc/cache/artifacts/<kind>/      |
                |    - *.md, *.json, *.sh, *.py (L3)  |
                +------------------+------------------+
                                   |
                                   v (on cache miss or self-heal)
                +-------------------------------------+
                | Agent CLI Adapter (internal/adapter)|
                | copilot / claude / codex / exec     |
                +-------------------------------------+
```

## Package layout

```text
ailc/
├── cmd/ailc/main.go               # Thin entrypoint
├── templates/                     # Embedded defaults materialized by `ailc init`
│   ├── config.yaml.tmpl
│   ├── stages/{discover,specify,plan,implement,verify,review}.{yaml,md.tmpl}
│   ├── artifacts/{decision,research,stage-scaffold}.tmpl
│   └── icm/                       # Embedded ICM second-brain templates (Layers 0-4)
├── internal/
│   ├── cli/                       # Subcommand router and flag handling
│   ├── config/                    # .ailc/config.yaml and StageManifest schemas
│   ├── workspace/                 # .ailc/ init, root discovery, stage add/remove, git hooks
│   ├── fingerprint/               # Git SHA, dirty diff hash, recursive ** glob hashing
│   ├── cache/                     # Pure-Go SQLite (WAL + FTS5) and artifact file store
│   ├── intel/                     # Fast repo scanner and context-pack collector
│   ├── icm/                       # ICM second-brain init, layer classification, incremental sync
│   ├── skill/                     # L3 parameterized executable scripts and self-healing
│   ├── distill/                   # Transcript distillation into decisions, research, or L3 skills
│   ├── mcp/                       # Stdio JSON-RPC 2.0 MCP server
│   ├── adapter/                   # Pluggable agent CLI adapters (exec, noop)
│   ├── stage/                     # Declarative pipeline engine, cache lookup, gates
│   └── tmpl/                      # Go text/template engine and helper functions
```

Every package has one job and communicates through plain Go structs. Nothing outside `internal/cache` touches SQLite directly, and nothing outside `internal/adapter` spawns external agent CLIs.

## Tiered intelligence cache (L1 -> L2 -> L3 -> Miss)

### L1: Exact fingerprint lookup
Used for deterministic reuse of repo maps, ICM files, and stage outputs.

- Fingerprints are built with `fingerprint.Composite(parts...)`, which SHA-256 hashes length-prefixed segments (`len:val|`) so adjacent fields can never collide.
- For a stage, the fingerprint combines: stage name, task string, SHA-256 of the raw prompt template file, optional git state (`HEAD` + dirty diff hash), optional `key_globs` file hashes, and SHA-256 of every upstream stage output consumed by that stage.
- On an L1 hit, `ailc` copies the cached artifact into `.ailc/runs/<run-id>/`, increments `hit_count`, and skips invoking the agent CLI completely.

### L2: Full-text search (SQLite FTS5 + BM25)
Used by `ailc cache lookup "<query>"` and the MCP `lookup` tool when you do not know the exact key.

- Every `Put` indexes `key`, `kind`, `tags`, and up to 64 KB of `body` into the `entries_fts` FTS5 virtual table.
- User queries are tokenized and sanitized into safe quoted FTS5 terms (`"term1" OR "term2"`) so punctuation never causes SQLite syntax errors.
- Results are ranked with SQLite `bm25(entries_fts)` and filtered in Go against TTL expiration and live `dep_hashes` file checks before returning. All rows are scanned and closed before follow-up tag reads and hit-count updates so the single-connection pool (`SetMaxOpenConns(1)`) never deadlocks.

### L3: Parameterized executable skills
Used by `ailc skill run <name>` and the MCP `run_skill` tool for recurring deterministic work that should not cost LLM tokens every time.

- Scripts are stored as executable (`0755`) files under `.ailc/cache/artifacts/skill/` and pinned in SQLite (`kind = "skill"`).
- Running a skill executes the local script directly (`.sh` or `.py`) with `AILC_REPO_ROOT` and `AILC_SKILL_PATH` set.
- **Self-healing (`--heal`):** When a cached script exits non-zero, `ailc` sends the script, arguments, and stderr trace to the configured agent adapter, extracts the repaired script from the response, overwrites the cached artifact atomically, and retries once.

### Miss and distillation
When a task misses the cache and runs through your agent CLI, `ailc` caches the stage output automatically (unless `cache.enabled: false` or `--adapter dry-run`). You can also feed raw session logs or meeting transcripts into `ailc distill --file session.log` to extract durable decisions, gotchas, and L3 skills back into the cache.

## Storage design

The store splits metadata from payload under `.ailc/cache/`:

- **`.ailc/cache/index.db`** (SQLite via `modernc.org/sqlite`, `PRAGMA auto_vacuum=INCREMENTAL`, WAL mode, `busy_timeout=5000`, `foreign_keys=ON`):
  - `entries` stores the primary key `key`, plus `kind`, `format`, `fingerprint`, `content_hash`, `git_sha`, `pinned`, `dep_hashes_json`, `metadata_json`, `artifact_path`, `size_bytes`, `ttl_seconds`, `hit_count`, `created_at`, `updated_at`, and `last_hit_at`.
  - `entry_tags` is a normalized `(entry_key, tag)` join table with `ON DELETE CASCADE`.
  - `entries_fts` is an FTS5 virtual table synced on every `Put`, `Invalidate`, and `Prune`.
  - Schema migrations are additive (`CREATE TABLE IF NOT EXISTS` plus safe `ALTER TABLE` for new columns), so upgrading `ailc` does not break existing project caches.
- **`.ailc/cache/artifacts/<kind>/<safe-key>-<hash12>.<ext>`**:
  - Written atomically via temp file + `chmod` + `os.Rename`.
  - Replacing an entry removes the previous artifact file on disk so stale versions do not pile up.
  - Because artifacts are plain files, humans and external tools can read or grep them without touching SQLite.

## Invalidation model

Stale context is worse than a cache miss because it quietly feeds wrong assumptions into an agent. `ailc` invalidates entries at four levels:

1. **Git state:** Repo maps key off `git HEAD` when the working tree is clean, or `HEAD` + `git status --porcelain` + `git diff HEAD` + file tree hash when dirty. Stage outputs with `use_git_sha: true` invalidate whenever `HEAD` or dirty state changes.
2. **Dependency file hashes (`--files` / `key_globs`):** Entries can pin specific file hashes in `dep_hashes_json`. Both `Search` (L2) and `Invalidate --stale` re-hash those files on disk and drop entries whose dependencies drifted.
3. **ICM content hashing:** `ailc icm sync` walks the local ICM directory plus any configured `icm.upstream_brains`. Each Markdown/text file is classified into `layer-0` through `layer-4` and keyed by content SHA-256. Unchanged files skip disk writes, modified files re-index, deleted files are pruned, and binary images/PDFs in `_reference/media/` are indexed as a lightweight manifest (path, byte size, short SHA-256) so raw binary data never enters a prompt.
4. **TTL, pinning, and git hooks:** Entries expire automatically when `ttl_seconds` elapses. Evergreen architectural decisions marked with `--pin` are immune to `--stale` and `prune` until explicitly edited or deleted by key. Running `ailc hooks install` appends `ailc cache invalidate --stale` to `.git/hooks/post-checkout` and `.git/hooks/post-merge`.

## Expected latency and storage footprint

These are architectural order-of-magnitude expectations on a typical developer laptop SSD (local SQLite + SHA-256, no network round-trips on cache hits). Actual numbers depend on repo size, disk speed, and your agent CLI.

### Latency by operation

| Operation | Expected latency | Token cost | What happens |
| --- | --- | --- | --- |
| L1 exact hit (`cache get`, cached stage) | ~1 to 5 ms | $0 | Primary-key SQLite lookup + single artifact file read |
| L2 fuzzy lookup (`cache lookup`, MCP `lookup`) | ~2 to 20 ms | $0 | FTS5 BM25 query + dep-hash check on matched entries |
| L3 skill run (`skill run`) | ~10 to 200 ms | $0 | Local subprocess execution (depends on script body) |
| Incremental `icm sync` (no edits) | ~5 to 30 ms | $0 | Walks brain dir, hashes files, hits L1 for every unchanged doc |
| Full `intel scan` (100 to 5,000 files) | ~15 to 250 ms | $0 | Directory walk (skipping `.git`, `node_modules`, `vendor`) + SQLite write |
| Cache miss (stage run, `distill`, `--heal`) | Seconds to minutes | Full LLM cost | Spawns configured agent CLI adapter and caches the output |

### Storage footprint

| Component | Typical size | Notes |
| --- | --- | --- |
| `ailc` compiled binary | ~12 to 18 MB | Single Go binary including embedded `modernc.org/sqlite` and templates |
| `.ailc/config.yaml` + `.ailc/stages/` | ~15 to 30 KB | Committed to git as plain-text YAML and templates |
| `.ailc/cache/index.db` (+ `-wal` / `-shm`) | ~100 KB to 5 MB | Scales with entry count and FTS5 token volume (64 KB FTS cap per entry) |
| `.ailc/cache/artifacts/` | ~1 to 20 KB per entry | Plain Markdown, JSON, or shell/Python scripts. Old versions are removed on overwrite |
| `.ailc/runs/<run-id>/` | ~10 to 100 KB per run | Saved hydrated prompts and stage outputs. Safe to delete periodically |

To keep disk usage bounded on long-lived repos, run `ailc cache prune --older-than 720h` (30 days) or enforce a hard byte cap with `ailc cache gc --max-mb 100`. `ailc cache gc` scores unpinned entries by `(hit_count + 1) / max(age_days, 0.25)`, evicts the lowest-value rows in 20% batches, deletes their artifact files, and runs `VACUUM` so SQLite actually shrinks `index.db` on disk. Pinned decisions and L3 skills are preserved.

## Extending and contracting

### Custom agent CLI adapters

Add an entry under `adapters:` in `.ailc/config.yaml`:

```yaml
adapters:
  my-agent:
    type: exec
    command: "my-agent-cli"
    prompt_mode: "arg" # "arg", "file", or "stdin"
    args:
      - "--prompt-file"
      - "{{.PromptFile}}"
      - "--output"
      - "{{.OutputFile}}"
    env:
      MY_AGENT_MODE: "non-interactive"
    timeout: "15m"
```

Template fields available in `args`: `{{.WorkDir}}`, `{{.RunID}}`, `{{.Stage}}`, `{{.Task}}`, `{{.Prompt}}`, `{{.PromptFile}}`, `{{.OutputFile}}`, and `{{.ArtifactDir}}`. Every exec adapter also receives `AILC_RUN_ID`, `AILC_STAGE`, `AILC_PROMPT_FILE`, `AILC_OUTPUT_FILE`, and `AILC_ARTIFACT_DIR` in its environment.

### Custom stages

Run `ailc stage add <name> --desc "..."` or drop two files into `.ailc/stages/`:
- `<name>.yaml` defines `inputs` (`include_repo_map`, `include_icm_layers`, `prior_stages`, `cache_kinds`, `cache_tags`), `cache` (`enabled`, `use_git_sha`, `key_globs`, `ttl`), and `gate` (`require_output`, `check_command`).
- `<name>.md.tmpl` is the Go `text/template` prompt rendered with `PromptContext`.

Remove stages from the active pipeline at any time with `ailc stage remove <name>` (add `--delete-files` to delete the YAML and template files too).

### MCP stdio server (`ailc mcp`)

`ailc mcp` speaks JSON-RPC 2.0 line-delimited messages on stdin/stdout (protocol version `2024-11-05`) with zero external MCP SDK dependencies. Supported methods are `initialize`, `notifications/initialized`, `ping`, `tools/list`, and `tools/call` across five tools: `lookup`, `get_context_pack`, `store_decision`, `run_skill`, and `cache_stats`.
