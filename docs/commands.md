# Command Reference

All commands discover the nearest `.ailc/config.yaml` walking upward from the current working directory.

## Workspace

```bash
ailc init [--dir .] [--profile full|standard|quick-fix|spec-only] [--adapter dry-run|copilot|claude|codex] [--with-icm] [--icm-dir brain] [--force]
ailc onboard
ailc doctor [--json]
ailc status
ailc adapter list
```

Personal per-developer overrides (such as `default_adapter`, `adapters.<name>.model`, or local `icm.upstream_brains`) can live in `.ailc/config.local.yaml`, which is gitignored automatically.

## Running the lifecycle

```bash
ailc run --task "..." \
  [--profile full|standard|quick-fix|spec-only] \
  [--adapter copilot|claude|codex|custom-stdin|dry-run] \
  [--model <model-name>] \
  [--from <stage>] [--to <stage>] \
  [--only a,b] [--skip c] \
  [--run-id <id>] [--resume <run-id>] [--no-cache] [--render-only]
```

## Stages

```bash
ailc stage list
ailc stage add <name> [--desc "..."] [--no-pipeline]
ailc stage remove <name> [--delete-files]
ailc stage render <name> --task "..." [--no-cache]
```

## Repository intelligence

```bash
ailc intel scan [--force] [--json]
ailc intel pack [--kinds decision,research] [--tags auth] [--layers 0,1,4] [--no-repo-map]
```

## ICM second brain

```bash
ailc icm init [--dir brain] [--force]
ailc icm sync [--force]
ailc icm status
```

## Intelligence cache

```bash
ailc cache put --key <key> --kind <kind> [--format md|json] [--tags a,b] [--files a.go,b.go] [--pin] [--ttl 24h] [--file path | --content text]
ailc cache get <key> [--raw]
ailc cache lookup "<query>" [--kind ...] [--tag ...] [--limit 5] [--format context|table|json]
ailc cache list [--kind ...] [--tag ...] [--prefix ...] [--all]
ailc cache invalidate [--key ...] [--kind ...] [--tag ...] [--stale] [--all]
ailc cache prune [--older-than 168h]
ailc cache gc [--max-mb 100]
ailc cache export [--file .ailc/seed/cache-seed.json] [--all] [--kinds decision,skill]
ailc cache import [--file .ailc/seed/cache-seed.json]
ailc cache roi
ailc cache stats
```

## L3 parameterized skills

```bash
ailc skill add <name> [--file script.sh | --content "..."] [--format sh|py] [--desc "..."] [--tags ...]
ailc skill list
ailc skill run <name> [--heal] [--adapter copilot] [-- arg1 arg2]
```

## Distillation, MCP server, and git hooks

```bash
# Extract decisions, research, or L3 skills from a transcript or log file
ailc distill [--file session.log | stdin] [--adapter copilot] [--kind auto|decision|research|skill] [--tags ...] [--pin]

# Expose lookup, get_context_pack, store_decision, run_skill, and cache_stats over stdio MCP
ailc mcp

# Install post-checkout and post-merge hooks to invalidate stale cache entries automatically
ailc hooks install
```
