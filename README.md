# t3-gov

**Modular local resource governor (`govd`) and optional BYO-cloud fleet controller (`fleetd`) for [T3 Code](https://github.com/pingdotgg/t3code), Claude Code, Codex CLI, Antigravity, and Cursor.**

> Respects T3 Code's primitives. Never forks or fights the control surface. Works standalone on a single macOS/Linux laptop with zero cloud dependencies, and scales horizontally across AWS (or any cloud) using the exact same host binary.

## What Problem It Solves

1. **Local Laptop Freezes Across Parallel Coding Harnesses:** Running parallel git-worktree agents across T3 Code, Claude Code, Codex, Antigravity, and Cursor triggers `N × auto` test/build bursts, duplicated 10+ container Docker stacks, duplicated stdio MCP servers & language servers, port collisions, and unified-memory swap thrashing.
2. **Cloud Offload Without Fighting T3 Code:** T3 Code is intentionally a single-host server (`statev2.sqlite`, 1-hop peer links, OS-user shell). Scaling it across cloud machines requires fixed-size hosts with warm standbys, Tailscale E2EE networking, pull-based task leases, zero static secrets on workers, and PR-level cost telemetry.

## Architecture at a Glance

The entire system is structured around **5 small, decoupled contracts (~22 methods total)**:

1. **`HarnessAdapter`** (`hook`, `run`) — `<10ms` `PreToolUse` command rewriter (no MCP token bloat, never sleeps inside hook timeouts).
2. **`OSAdapter`** (`memoryState`, `applyThrottle`, `cowClone`, `installService`) — macOS (`launchd`, `vm_stat`, `nice 10` + `SIGSTOP`/`SIGCONT`, APFS `cp -Rc`) ↔ Linux (`systemd`, PSI, `cgroups v2`, XFS `--reflink`).
3. **`StackPlugin`** (`ensureShared`, `provision`, `env`, `hibernate`, `teardown`) — Composable per-repo dev-stack isolation via `gov.toml` (Postgres `FILE_COPY` template clones, ClickHouse DB caps, Valkey ACL prefixes, CoW `node_modules`, wake-on-hit `*.localhost` proxy).
4. **`HostProvider`** (`list`, `start`, `stop`, `spawn`, `terminate`) — Optional BYO-cloud VM lifecycle (AWS EC2 reference driver; GCP/Hetzner/bare-metal pluggable).
5. **`WorkQueue` + `IdentityBroker`** — Optional pull-based task leases (DynamoDB / Postgres `SKIP LOCKED`) + short-lived 1h GitHub App tokens + egress credential proxy.

## Documentation

- **[docs/architecture.md](docs/architecture.md)** — Full reconciled architecture, T3 Code v0.1.16 primitives & non-goals, exact Go contract signatures, macOS/Linux OS design, cloud security & OTel FinOps.
- **[docs/plan.md](docs/plan.md)** — Phased implementation plan broken into **3 Releases / 14 vertical slices** (starting with read-only `gov doctor` + `gov top`), each with exact file targets, acceptance criteria, and verification commands.
- **[examples/seamind.gov.toml](examples/seamind.gov.toml)** — Reference `gov.toml` for a multi-service Next.js + FastAPI + Postgres + ClickHouse + Valkey monorepo.
- **[CLAUDE.md](CLAUDE.md)** / **[AGENTS.md](AGENTS.md)** — Engineering rules and workflow for agents implementing slices in this repo.

## Status

**Planning complete — ready for Slice 0 (Go repo bootstrap) and Release 1 (`gov doctor` + `gov top`).**
