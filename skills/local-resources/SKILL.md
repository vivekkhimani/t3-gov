---
name: local-resources
description: >-
  Explains how t3-gov manages local RAM, test/build slots, and worktree databases
  transparently on this machine. Activate only when inspecting queue/memory status
  or isolated worktree environment variables.
---

# Local Resource Governance (`t3-gov`)

Heavy commands (`pytest`, `playwright`, `next build`, `eslint`, `docker build`)
are governed transparently below the LLM via `PreToolUse` hooks — run normal
commands as usual without calling any MCP tools first.

- **Check live host load & daemon state:** `gov status` or `gov doctor`
- **Inspect worktree DBs, ports & `.env`:** `gov wt env` (managed via `gov.toml`)
- **Do not run per-worktree `docker compose up`** when `gov.toml` manages a shared
  data plane; use `gov wt up` for an isolated Postgres/ClickHouse/Valkey clone.
- **If a command reports `[gov] queued`:** wait for the slot — foreground turns
  are prioritized automatically and identical clean-tree checks deduplicate.
