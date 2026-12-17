# CLAUDE.md

Rules and engineering conventions for working in `t3-gov`. Read **[docs/architecture.md](docs/architecture.md)** and **[docs/plan.md](docs/plan.md)** before implementing any slice.

## Core Non-Negotiables

1. **Never fork or duplicate T3 Code primitives.** T3 Code owns threads, providers, SQLite `statev2`, UI, git worktrees, checkpoints, `t3.json`, `/mcp`, 1-hop peer links, `preview_*`, and `device_*`. `t3-gov` only builds what T3 explicitly declares non-goals.
2. **Strict plane separation (zero cloud leakage into `gov`).**
   - `cmd/gov` (`gov` / `govd`) MUST compile with **zero cloud SDKs** (no AWS SDK, no Terraform dependencies). Local laptop users never pay cloud complexity.
   - `cmd/fleetd` (Plane 3) imports `internal/fleet` and talks to `govd` only over its local status/lease contract.
3. **Never use `taskpolicy -b` on macOS.** Benchmarks show `PRIO_DARWIN_BG` causes 200× I/O starvation under heavy contention (3s → 668s). Always use `nice 10` for overflow background slots and `SIGSTOP`/`SIGCONT` for critical memory-pressure pause/resume on macOS.
4. **Never block/sleep inside `PreToolUse` hooks.** `gov hook pre-tool` MUST complete in **<10 ms** (target ~4 ms for light commands). Heavy commands are rewritten to `gov run -- <cmd>` so queuing, ETA streaming, and lease tracking execute inside the normal tool budget—never hitting 30s hook timeouts.
5. **No always-on MCP token bloat.** Do not require agents to call MCP tools before shell commands. Governance happens transparently below the LLM; keep any agent-facing guidance in a tiny (~25-line) progressive-disclosure `SKILL.md`.
6. **Respect the 5 contracts.** Every cross-layer interaction goes through the small interfaces defined in `docs/architecture.md` (`HarnessAdapter`, `OSAdapter`, `StackPlugin`, `HostProvider`, `WorkQueue` + `IdentityBroker`).
7. **Measure before tuning.** Release 1 (`gov doctor` + `gov top`) is strictly read-only—it must never kill, pause, or mutate any process or container.

## Tech Stack & Toolchain

- **Language:** Go (single static binary per platform: `darwin/arm64`, `darwin/amd64`, `linux/arm64`, `linux/amd64`).
- **Config:** TOML (`gov.toml` per repo + `~/.config/gov/config.toml` per user).
- **IPC:** Newline-delimited JSON over Unix domain socket (`~/.local/run/govd.sock`).
- **Testing:** Every slice ships with unit tests (`go test ./...`), race detector clean (`go test -race ./...`), and a runnable CLI verification command documented in `docs/plan.md`.

## Working a Slice

1. Check **[docs/plan.md](docs/plan.md)** for the next unfinished slice.
2. Keep each PR/commit scoped to **one vertical slice**—do not pull future slices forward.
3. Verify all acceptance criteria and tests for the slice, then check off the slice in `docs/plan.md` in the same commit.
