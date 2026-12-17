# CLAUDE.md

Rules and engineering conventions for working in `t3-gov`. Read **[docs/architecture.md](docs/architecture.md)** and **[docs/plan.md](docs/plan.md)** before implementing any slice.

## Core Non-Negotiables

1. **Never fork or duplicate T3 Code primitives.** T3 Code owns threads, providers, SQLite `statev2`, UI, git worktrees, checkpoints, `t3.json`, `/mcp`, 1-hop peer links, `preview_*`, and `device_*`. `t3-gov` only builds what T3 explicitly declares non-goals.
2. **Keep cloud dependencies out of gov.** The local CLI and daemon must compile without cloud SDKs or Terraform. Fleet dispatch is disabled. Validate a single durable T3 host before attempting multi-host automation.
3. **Tie resources to the checkout.** Prepare them in the first effective blocking T3 creation action. Verify the app consumes the isolated environment. A turn ending or thread settling never authorizes database deletion. Preserve uncertain ownership for review.
4. **Prefer native runner limits.** Use optional admission for measured bottlenecks. Never require a global shell hook or an MCP call before tasks. Optional pre-tool hooks have a 10 ms budget. Leave waiting to `gov run`. On macOS use `nice` for background slots and avoid `taskpolicy -b`.
5. **Keep diagnostics read-only.** `gov doctor` and `gov top` must never pause, kill or mutate processes or containers.
6. **Respect the boundaries in [the architecture](docs/architecture.md).** Keep provider integration optional and cloud prototypes separate from local resource ownership.
7. **Measure before tuning.** Keep history opt-in and aggregate-only. Verify isolation and responsiveness alongside throughput. Never publish private workload identifiers or infer agent productivity from command counts.

## Tech Stack & Toolchain

- **Language:** Go (single static binary per platform: `darwin/arm64`, `darwin/amd64`, `linux/arm64`, `linux/amd64`).
- **Config:** TOML (`gov.toml` per repo + `~/.config/gov/config.toml` per user).
- **IPC:** Newline-delimited JSON over Unix domain socket (`~/.local/run/govd.sock`).
- **Testing:** Every slice ships with unit tests (`go test ./...`), race detector clean (`go test -race ./...`), and a runnable CLI verification command documented in `docs/plan.md`.

## Working a Slice

1. Check **[docs/plan.md](docs/plan.md)** for the next unfinished slice.
2. Keep each PR/commit scoped to **one vertical slice**—do not pull future slices forward.
3. Verify all acceptance criteria and tests for the slice, then check off the slice in `docs/plan.md` in the same commit.
