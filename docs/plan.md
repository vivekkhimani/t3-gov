# Implementation Plan — `t3-gov` (3 Releases · 14 Vertical Slices)

> **How to use this plan:** Every slice is a self-contained vertical deliverable with explicit files, design boundaries, acceptance criteria, and verification commands. Execute slices **in order** (1 slice = 1 focused session/PR), checking off each slice once verified.

---

## Progress Tracker

### Release 1 — Read-Only Local Telemetry & Diagnostics (Zero Risk)
- [x] **Slice 0:** Go Repo Bootstrap, CLI Skeleton, `OSAdapter` Contract & CI
- [x] **Slice 1:** `gov doctor` — Process Attribution & RAM Waste Auditor
- [x] **Slice 2:** `gov top` — Live TUI Grouped by Harness, Session & Worktree

### Release 2 — Local Resource Governor & Pluggable Stack Broker
- [x] **Slice 3:** `govd` Daemon, Unix Socket IPC, `gov.toml` Config & Service Installer
- [x] **Slice 4:** Anti-TOCTOU RAM Ledger, Weighted Slot Queue, Peak-RSS Learner & Run Deduplication
- [x] **Slice 5:** `setpgid` Reaper, Foreground Priority, `nice 10`/`SIGSTOP` Watchdog, `cgroups v2` & POSIX Jobserver
- [x] **Slice 6:** `<10ms` `HarnessAdapter`s (`gov hook pre-tool`, `gov install`) & Progressive `SKILL.md`
- [x] **Slice 7:** `StackPlugin` Core + Shared Data Plane (`pg-template`, `clickhouse-db`, `valkey-prefix`, `compose-guard`)
- [x] **Slice 8:** `cow-dir` (APFS/XFS Clones), Wake-on-Hit `*.localhost` Proxy & Idle Dev-Server Hibernation
- [x] **Slice 9:** Shared stdio MCP Multiplexer (`gov mcp-mux`) & End-to-End Monorepo Dogfooding

### Release 3 — Optional BYO-Cloud T3 Fleet on AWS (`fleetd`)
- [x] **Slice 10:** Golden AMI (Packer) + Phase 1 Vertical AWS Host (Terraform + Tailscale) & Host Validation
- [x] **Slice 11:** Zero-Secret `IdentityBroker` (GitHub App 1h, Bedrock IAM, Egress Proxy) & OTel GenAI FinOps
- [x] **Slice 12:** `fleetd` Horizontal Star Fleet (`HostProvider` Warm Standby + Pull `WorkQueue` + Worker Loop)
- [x] **Slice 13:** Open-Source Packaging (GoReleaser, Homebrew Tap, Multi-Stack Examples, Docs)

---

## Release 1: Read-Only Local Telemetry & Diagnostics

> **Goal:** Ship immediate value with **zero enforcement risk**. Measure where RAM and CPU actually go on macOS/Linux before writing any scheduler thresholds.

### Slice 0 — Go Repo Bootstrap, CLI Skeleton, `OSAdapter` Contract & CI
- **Prerequisite:** Ensure Go (`>=1.23`) is installed locally (`brew install go` on macOS).
- **Files to create:**
  - `go.mod`, `Makefile` (`build`, `test`, `test-race`, `lint`, `install`)
  - `cmd/gov/main.go` (subcommand router: `version`, `doctor`, `top`, `daemon`, `hook`, `run`, `wt`, `install`, `mcp-mux`)
  - `internal/osadapter/adapter.go` (Contract 2 interface: `MemoryState`, `ApplyThrottle`, `CowClone`, `InstallService`)
  - `internal/osadapter/darwin.go` (real macOS `vm_stat` + `sysctl` + `memory_pressure` parser; stubbed throttle/clone)
  - `internal/osadapter/linux.go` (real `/proc/meminfo` + `/proc/pressure/memory` parser; stubbed throttle/clone)
  - `.github/workflows/ci.yml` (`go test -race ./...`, `golangci-lint`, cross-compile `darwin/arm64` + `linux/arm64` + `linux/amd64`)
- **Acceptance criteria:**
  - `gov version` builds cleanly in <2s and prints version + detected OS/arch + live `MemoryState` (`avail_gb`, `total_gb`, `pressure`).
  - `cmd/gov` has **zero** cloud SDK imports (verified by a unit test checking `go list -deps ./cmd/gov`).
  - `go test -race ./...` passes on macOS and Linux.

### Slice 1 — `gov doctor`: Process Attribution & RAM Waste Auditor
- **Goal:** One command that scans the machine read-only and exposes exact RAM waste across all coding harnesses.
- **Files to create:**
  - `internal/telemetry/proctree.go` — Cross-platform process scanner (PID, PPID, PGID, RSS, CPU%, CWD, full command line; uses `ps`/`lsof`/procfs without sudo).
  - `internal/telemetry/classify.go` — Walks ancestor chains to attribute every process to:
    - **Harness:** `t3code`, `claude-code`, `codex`, `antigravity`, `cursor`, `standalone`
    - **Worktree:** resolves CWD to git worktree root + branch name
    - **Role:** `mcp-stdio`, `lsp` (`tsserver`, `pyright`, `basedpyright`, `ty`, `rust-analyzer`), `dev-server` (`next`, `vite`, `uvicorn`, `storybook`), `browser` (headless Chromium/Playwright), `test-runner` (`pytest`, `vitest`, `jest`), `docker`, `agent`
  - `internal/telemetry/doctor.go` — Computes concrete findings with estimated savings:
    1. Duplicated stdio MCP servers (`N` identical servers across sessions → potential savings via `mcp-mux`).
    2. Multiple LSP instances (`tsserver`, `pyright`) and idle/orphaned dev servers or headless Chromium processes.
    3. Docker/OrbStack container count & duplicated Postgres/ClickHouse/Valkey instances.
    4. macOS hygiene checks: Spotlight indexing enabled on worktree directories, Time Machine exclusions, missing OrbStack.
  - `cmd/gov/doctor.go` — Human-readable table + `--json` output.
- **Acceptance criteria:**
  - Strictly read-only (zero `kill`, zero file writes).
  - Runs in **<1.5 seconds** on a busy Mac with 300+ processes.
  - Unit tests with recorded fixture process trees verify attribution, orphan detection, and savings math.
  - Dogfooded live on your Mac to capture real baseline numbers!

### Slice 2 — `gov top`: Live Cross-Harness Resource TUI
- **Goal:** Real-time terminal view grouped by `(harness, session, worktree)`.
- **Files to create:**
  - `cmd/gov/top.go` + `internal/tui/top.go` (Bubble Tea or clean ANSI full-screen TUI refreshing every 2s).
  - Displays header bar (`Memory: used/total GB`, `pressure: normal|warn|critical`, `Swap used`, `Active harnesses`) + grouped worktree table (`WORKTREE`, `HARNESS`, `BRANCH`, `RSS`, `CPU%`, `PROCS`, `TOP ROLES`).
  - Interactive read-only keybindings: `[s]` sort by RAM/CPU, `[g]` toggle group by worktree vs harness vs role, `[f]` filter, `[q]` quit.
- **Acceptance criteria:**
  - Zero flicker, <1% CPU overhead while open, cleanly restores terminal state on `Ctrl-C`.
  - Runs cleanly both standalone (direct process scan) and later connected to `govd.sock` (showing live slot queues & leases once Slice 3–4 land).

---

## Release 2: Local Resource Governor & Pluggable Stack Broker

> **Goal:** Eliminate freezes, duplicate containers, port collisions, and orphan processes across all harnesses with `<10ms` overhead on light commands.

### Slice 3 — `govd` Daemon, Unix Socket IPC, `gov.toml` Config & Service Installer
- **Files to create:**
  - `internal/config/config.go` — Loads user config (`~/.config/gov/config.toml`) merged with nearest repo `gov.toml` (hot-reloaded on mtime change). Validates class definitions, slot limits, RAM ratios, and plugin blocks.
  - `internal/core/ipc.go` — Newline-delimited JSON RPC over `~/.local/run/govd.sock` (mode `0600`) with persistent connection tracking (detects client disconnect/EOF cleanly).
  - `internal/core/daemon.go` — Core `govd` lifecycle, PID file, graceful shutdown, `Snapshot()` RPC.
  - `internal/osadapter/service_darwin.go` (`launchd` plist at `~/Library/LaunchAgents/dev.t3gov.govd.plist`) & `service_linux.go` (`systemd --user` unit).
  - `cmd/gov/daemon.go` (`gov daemon start|stop|status|run`) & `cmd/gov/status.go`.
- **Acceptance criteria:**
  - `gov daemon start` installs and starts `govd`; `gov status` queries `~/.local/run/govd.sock` in <5 ms.
  - Stale socket recovery works cleanly after an unclean kill (`SIGKILL`).

### Slice 4 — Anti-TOCTOU RAM Ledger, Weighted Slot Queue, Peak-RSS Learner & Run Dedup
- **Files to create:**
  - `internal/core/scheduler.go` — Atomic admission engine:
    - Enforces per-class `max_concurrent` (e.g., `browser-e2e: 1`, `docker-build: 1`, `heavy-js: 2`, `backend-test: 2`).
    - Anti-TOCTOU RAM ledger: atomically reserves `est_ram_mb` before granting a slot; checks `(live_rss + reserved_ram) <= max_reserved_ram_ratio * total_ram` and `pressure != critical`.
    - Priority FIFO queue: boosts the foreground/focused harness session ahead of background agents; streams `Queued { pos, holder, eta }` every 5s.
  - `internal/core/rss_learner.go` — Persists EMA of observed peak RSS per `(repo, class, cmd_signature)` in `~/.local/state/gov/stats.json` so estimates self-calibrate after 2–3 runs.
  - `internal/core/dedup.go` — Identical-run coalescing: if a read-only/idempotent class (`test`, `lint`, `typecheck`) matches an in-flight `(repo, git_tree_sha, cmd, env_hash)`, attaches the second caller as a subscriber streaming identical stdout/stderr and exit code.
- **Acceptance criteria:**
  - Race-free concurrency test (`go test -race`) simulating 10 simultaneous `AcquireLease` bursts verifies zero over-admission, strict FIFO + foreground priority, and dedup coalescing.

### Slice 5 — `setpgid` Reaper, `nice 10`/`SIGSTOP` Watchdog, `cgroups v2` & POSIX Jobserver
- **Files to create:**
  - `cmd/gov/run.go` — Executes wrapped commands inside their own process group (`SysProcAttr{Setpgid: true}`), holds lease socket open, reports `Rusage.Maxrss` on exit, applies configured `rewrite_flags` (`-n auto → -n 2`) and `overflow_env` (`NODE_OPTIONS=--max-old-space-size=2048`) only on Slot 2+.
  - `internal/core/reaper.go` — Watches lease sockets; on EOF or timeout, terminates `-pgid` (`SIGTERM` → 3s → `SIGKILL`). Also exposes `gov reap` for manual orphan cleanup.
  - `internal/core/watchdog.go` — Polls `OSAdapter.MemoryState()` every 1s:
    - Slot 1 runs at normal priority (zero slowdown).
    - Overflow slots (`>=2`) run at `nice 10` on macOS (**explicitly never `taskpolicy -b`**) or lower `cpu.weight` in Linux `cgroups v2`.
    - On `critical` memory pressure: sends `SIGSTOP` (macOS) / cgroup freeze (Linux) to lowest-priority background `pgid` and `SIGCONT` / unfreeze once pressure returns to `normal`.
  - `internal/core/jobserver.go` — Standalone POSIX `make` jobserver FIFO (`MAKEFLAGS=--jobserver-auth=fifo:<path>`) with `N = num_cpu - 2` tokens shared cooperatively across parallel `make`/`cargo`/`ninja` builds.
- **Acceptance criteria:**
  - Integration test spawns a multi-child process tree via `gov run`, kills `gov run` mid-flight, and proves **zero** orphaned child processes remain within 4s.
  - Watchdog unit/integration test verifies `SIGSTOP` → `SIGCONT` transition under simulated critical memory pressure and verifies Slot 1 is never demoted.

### Slice 6 — `<10ms` `HarnessAdapter`s (`gov hook`, `gov install`) & Progressive `SKILL.md`
- **Files to create:**
  - `internal/config/classifier.go` — Zero-allocation regex/prefix classifier (light commands `ls`/`rg`/`git`/`cat`/`jq`/`head`/`tail` pass through in ~3–5 ms without touching `govd.sock`; heavy commands return `rewrite`; `docker compose up` in a managed repo returns `redirect`).
  - `cmd/gov/hook.go` — `gov hook pre-tool --harness <claude|codex|antigravity|cursor>` reading stdin JSON and emitting harness-exact JSON (`updatedInput` / `overwrite.CommandLine`).
  - `internal/harness/{claude,codex,antigravity,t3,cursor}.go` — Idempotent installers (`gov install --harness all`) that wire hooks, generate `.codex/rules/gov.rules` `execpolicy` allow rules, create scoped `PATH` shims (`~/.local/share/gov/shims` with `GOV_ACTIVE=1` loop guard), and validate `t3.json` snippets.
  - `skills/local-resources/SKILL.md` — ~25-line progressive-disclosure skill (0 tokens in normal coding loops; teaches agents `gov wt env` / `gov status` only when asked).
- **Acceptance criteria:**
  - Benchmark test proves `gov hook pre-tool` executes in **<10 ms p99** end-to-end (process spawn + classify + JSON emit).
  - Golden JSON tests verify exact hook output format for Claude Code, Codex CLI, and Antigravity.

### Slice 7 — `StackPlugin` Core + Shared Data Plane (`pg-template`, `clickhouse-db`, `valkey-prefix`)
- **Files to create:**
  - `internal/plugins/registry.go` — Contract 3 interface + external executable plugin runner (`exec:` plugins speaking JSON stdin/stdout so any community stack works).
  - `internal/plugins/pg_template.go` — Manages 1× shared Postgres, auto-builds/refreshes `<tpl>` DB when migration directory hash changes, clones per-worktree DB via `CREATE DATABASE <wt> TEMPLATE <tpl> STRATEGY = FILE_COPY`, drops on teardown.
  - `internal/plugins/clickhouse.go` — Manages 1× shared ClickHouse (applying sandbox `nofile` rlimit), creates `wt_<slug>` DB + scoped user + `SETTINGS PROFILE` (`max_memory_usage`), drops on teardown.
  - `internal/plugins/valkey.go` — Manages 1× shared Valkey, creates per-worktree ACL user `~wt_<slug>:*`, revokes on teardown.
  - `internal/plugins/compose_shared.go` — Starts only the declared `shared_data_plane.services` once and guards against duplicate per-worktree `docker compose up`.
  - `cmd/gov/wt.go` — `gov wt up | down | env | list` (writes isolated worktree `.env` / `.env.local` and deterministic port blocks).
- **Acceptance criteria:**
  - Provisioning a fresh worktree against a pre-migrated Postgres template completes in **<1 second** and passes an isolated read/write test across two concurrent worktrees with zero cross-contamination.

### Slice 8 — `cow-dir` (APFS/XFS Clones), Wake-on-Hit `*.localhost` Proxy & Idle Hibernation
- **Files to create:**
  - `internal/plugins/cow_dir.go` — Maintains warm dependency trees keyed on lockfile SHA (`~/.cache/gov/warm/<repo>/<sha>/node_modules`) and clones via `OSAdapter.CowClone` (`cp -Rc` on macOS APFS, `cp -a --reflink=auto` on Linux XFS/Btrfs).
  - `internal/plugins/local_proxy.go` — Embedded lightweight reverse proxy (or Caddy admin API adapter) routing `http(s)://<slug>.<app>.localhost` → worktree's dynamic port, tracking last-request timestamp per worktree.
  - `internal/core/hibernator.go` — Stops tracked worktree dev servers (`next dev`, `uvicorn`) after `idle_dev_server_ttl` (default 20m) while keeping DBs warm; when the proxy receives a request for a hibernated worktree, transparently restarts the dev server, holds the connection briefly until healthcheck passes, and proxies the response!
- **Acceptance criteria:**
  - Cloning a ~1 GB `node_modules` via `cow-dir` completes in **<1 second** with ~0 additional physical disk usage on APFS.
  - Hibernation test confirms dev server stops after TTL, RAM drops, and `curl http://wt-a.app.localhost` wakes it transparently.

### Slice 9 — Shared stdio MCP Multiplexer (`gov mcp-mux`) & Monorepo Dogfooding
- **Files to create:**
  - `internal/mcpmux/mux.go` — Shares one persistent backend process per stateless stdio MCP server across all standalone Claude Code / Codex / Antigravity / Cursor sessions, multiplexing JSON-RPC request IDs cleanly over Unix socket shims.
  - `examples/fullstack-monorepo/gov.toml` & `examples/fullstack-monorepo/t3.json` — Verified end-to-end configs for a multi-service monorepo.
- **Acceptance criteria:**
  - Running 4 parallel sessions connected to the same MCP server spawns **1** backend process instead of 4.
  - End-to-end stress test on a multi-service monorepo: spin up 4 parallel worktrees simultaneously running `pytest`, `eslint`, `next dev`, and `test-storybook` → `gov top` stays green, macOS `memory_pressure` stays `normal`, zero `EADDRINUSE`, zero zombie processes after settle.

---

## Release 3: Optional BYO-Cloud T3 Fleet on AWS (`fleetd`)

> **Goal:** Offload heavy multi-agent fleets onto AWS with identical `govd` host behavior, Tailscale E2EE, zero static secrets, and pluggable cloud drivers.

### Slice 10 — Golden AMI (Packer) + Phase 1 Vertical AWS Host (Terraform + Tailscale)
- **Prerequisite (Day 1 human action):** Create dedicated `dev-agents` AWS account (`Workloads › NonProd`) and submit **Amazon Bedrock Claude quota increase** (new accounts start at `0`).
- **Files to create:**
  - `deploy/aws/packer/t3-worker.pkr.hcl` — Builds nightly Ubuntu 24.04 ARM64 (`m8g`/`r8g`) Golden AMI with `govd`, `t3`, Tailscale, Docker + ECR credential helper, XFS `reflink=1` data volume setup, Playwright Chromium `/ms-playwright`, **`/etc/t3code/policy.json`** (locking `connect: false`, `CLAUDE_CODE_USE_BEDROCK=1`, `storageCleanup`, `telemetry: false`, and `idleCompaction` before cache expiry), and pluggable repo warmup script (Python 3.15/3.14/3.12, Node 26 + npm 12, Terraform 1.17.3, pre-pulled ECR images).
  - `deploy/aws/terraform/` — Minimal, reusable Terraform module provisioning VPC private subnet, IAM Instance Profile (IMDSv2 hop-limit=1), Security Group (zero inbound ports), 1× `m8g.4xlarge` (16 vCPU / 64 GiB) or `r8g.4xlarge` (128 GiB) host with `t3 serve --tailscale-serve` + `t3 service protect`, `T3CODE_OTLP_*_URL`/`T3CODE_OTLP_HEADERS` env vars, and off-hours EventBridge stop schedule.
  - `docs/cloud-host-validation.md` — Checklist verifying unattended `t3 environment link` pairing flags, `t3 policy check`, and live `runOnWorktreeCreate (async: false)` timing on the first host.
- **Acceptance criteria:**
  - `terraform plan` clean; host boots from AMI, joins tailnet automatically via ephemeral OAuth key, pairs to laptop T3 Desktop over Tailscale HTTPS, and runs a full monorepo worktree + `preview_*` tunnel from your MacBook.

### Slice 11 — Zero-Secret `IdentityBroker` & OTel GenAI FinOps
- **Files to create:**
  - `internal/fleet/broker/github_app.go` — Mints 1-hour repo-scoped GitHub App installation tokens + `git` credential helper (zero PATs/SSH keys on workers).
  - `internal/fleet/broker/egress_proxy.go` (or Envoy/Infisical sidecar config in `deploy/aws/proxy/`) — Host-level MITM/forward proxy substituting dummy placeholder tokens for real private-registry (`PRIVATE_REGISTRY_TOKEN`) and non-Bedrock LLM credentials strictly on allowlisted hosts.
  - `deploy/aws/otel/` — Node OTel Collector config ingesting Claude Code, Codex, and T3 OTLP streams + `cAdvisor`/`node_exporter` → CloudWatch alarms (kill switch) + Langfuse v3 / Grafana **Cost per Merged PR** dashboard.
- **Acceptance criteria:**
  - `env` and `~/.npmrc` inside an agent shell contain **zero** real GitHub, npm, or LLM secrets, yet `git push`, `npm ci`, and multi-provider agent turns all succeed and report token + compute USD tagged by `git.branch`.

### Slice 12 — `fleetd` Horizontal Star Fleet (`HostProvider` + Pull `WorkQueue`)
- **Files to create:**
  - `internal/fleet/hostprovider/provider.go` (Contract 4) + `aws/ec2.go` (manages fixed-size worker pool + stopped warm standby instances + Tailscale/T3 Hub 1-hop auto-linking).
  - `internal/fleet/queue/queue.go` (Contract 5) + `dynamodb/dynamodb.go` + `postgres/postgres.go` (`FOR UPDATE SKIP LOCKED`).
  - `cmd/fleetd/main.go` — Two modes:
    - `fleetd hub`: Runs on `t3-hub`, monitors queue depth + `t3_environment_read` across linked workers, wakes stopped standbys when queued tasks > active headroom, stops workers idle >30m.
    - `fleetd worker`: Runs on each worker host, checks local `govd` headroom, pulls a leased task, renews heartbeat every 30s, launches local `t3 thread start` in a `gov wt up` worktree, pushes branch/opens PR, completes lease & runs `gov wt down`.
- **Acceptance criteria:**
  - Killing a worker mid-task causes its lease to expire cleanly and a second worker to pick up and finish the task without manual intervention.
  - Idle workers auto-stop after 30 minutes ($0 compute burn) and wake in <45 seconds when new tasks enqueue.

### Slice 13 — Open-Source Packaging & Multi-Stack Examples
- **Files to create:**
  - `.goreleaser.yml` (signed macOS universal + Linux arm64/amd64 binaries + Homebrew formula).
  - `examples/{nextjs-fastapi,rails-postgres,rust-cargo,go-service}/gov.toml` + `t3.json`.
  - `CONTRIBUTING.md` (how to write a 5-verb `StackPlugin` or 150-LOC `HostProvider` for Hetzner/GCP/Fly).
- **Acceptance criteria:**
  - Clean `brew install` (or `curl | sh`) installs `gov` on a fresh Mac; `gov doctor` works out of the box with zero config file required.
