# t3-gov

[![CI](https://github.com/vivekkhimani/t3-gov/actions/workflows/ci.yml/badge.svg)](https://github.com/vivekkhimani/t3-gov/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/vivekkhimani/t3-gov)](https://github.com/vivekkhimani/t3-gov/releases)
[![Go](https://img.shields.io/badge/Go-1.24%2B-00ADD8?logo=go&logoColor=white)](go.mod)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

**Run more parallel coding agents on the same machine — without freezing your laptop or duplicating your dev stack.**

`t3-gov` is a single, lightweight Go companion (`gov`) for [T3 Code](https://github.com/pingdotgg/t3code) — and standalone Claude Code, Codex CLI, and Antigravity sessions — on macOS and Linux. It gives you cross-harness memory visibility, shared-yet-isolated worktree resources across your services, and optional host guardrails, with **zero cloud SDK dependencies** and without forking or fighting T3 Code's primitives.

[Why t3-gov](#why-t3-gov) · [Quick Start](#quick-start) · [Command Tour](#command-tour) · [Pluggable Stack](#pluggable-stack-support) · [Benchmarks](#verified-local-benchmark) · [Roadmap](#roadmap)

> **Development preview:** Checkout ownership safeguards, `gov wt exec`, and `gov history` live on `main` (build from source while `v0.2.0` is prepared). If you installed `v0.1.0`, remove automatic `gov wt down` settlement actions before upgrading — see [upgrade notes](docs/worktrees.md#upgrading-from-v010).

---

## Why `t3-gov`?

Running 3–6 coding agents concurrently in separate git worktrees feels great — right up until your machine hits the wall:

- **Duplicated dev stacks:** Every worktree wants its own Docker Compose stack, Postgres/ClickHouse/Valkey containers, hardcoded ports, and gigabytes of `node_modules`.
- **Blind memory pressure:** When unified memory starts swapping to disk, Activity Monitor won't tell you *which* worktree, agent harness, or orphaned test runner is consuming 12 GB.
- **Multiplicative bursts:** Two background agents kick off Playwright, `pytest -n auto`, or `next build` at the same time and turn an interactive laptop into a slideshow.
- **No clean path past one laptop:** Scaling onto a bigger remote host shouldn't mean abandoning T3 Code or maintaining a bespoke agent orchestrator.

---

## How It Fits With T3 Code

`t3-gov` stays strictly **underneath** T3 Code. T3 owns the agent workflow; `gov` owns host visibility and per-checkout resources — identically on a laptop and on a remote Linux host.

```mermaid
flowchart LR
    T3["T3 Code Client\nThreads · Providers · Diffs · Pairing"]

    subgraph HOST["Local Mac or Remote Linux Host"]
        SRV["T3 Server + Git Worktrees\nworktree-a · worktree-b · worktree-c"]
        GOV["gov CLI & optional govd\ndoctor · top · history · wt · run · reap"]
        SVC["Shared Host Services (1x)\nPostgres · ClickHouse · Valkey\nAPFS/XFS CoW deps · Port blocks"]

        SRV -->|"Saved setup action (async: false)"| GOV
        GOV -->|"Isolated DBs, namespaces, .env.gov"| SVC
    end

    T3 <-->|"Native T3 HTTP / WS / Tailscale"| SRV
```

| Responsibility | Owner |
| :--- | :--- |
| Threads, models, providers, diffs, git worktrees, remote pairing & delegation | **T3 Code** (untouched) |
| Cross-harness RAM/CPU diagnostics & local trend history (`doctor`, `top`, `history`) | **`t3-gov`** |
| Shared dev services with per-checkout isolation (`init`, `wt up/exec/list/down`) | **`t3-gov`** |
| Optional host admission queue, `setpgid` orphan reaping & runner limits (`daemon`, `run`, `reap`) | **`t3-gov`** |

---

## Quick Start

### 1. Install

Build from `main` for the latest checkout lifecycle and local history (see [docs/install.md](docs/install.md) for prebuilt release binaries, `install.sh`, `go install`, `.deb`/`.rpm`/`.apk`, and GHCR container images):

```sh
git clone https://github.com/vivekkhimani/t3-gov.git
cd t3-gov
make install   # installs atomically to ~/.local/bin/gov
```

### 2. Audit your machine right now (read-only, zero config)

```sh
gov doctor          # attributes processes by harness, role & worktree; flags waste
gov top             # live TUI grouped by worktree, harness, or role (use --once for scripts)
```

```text
gov doctor (read-only · scanned 613 processes in 436ms)
Memory:   [███████████░░░] 80%  used=12.87 / 16.00 GB · avail=3.13 GB · swap=14.26 GB · pressure=normal
Tracked:  70 dev/harness processes · 2.65 GB RSS · 3 running container(s)

TOP WORKTREES
WORKTREE              HARNESS      BRANCH                PROCS  RSS
app/wt-auth           t3code       feat/auth             8      641.0 MB
app/wt-billing        claude-code  fix/webhook-retries   4      399.7 MB
app/wt-search         t3code       feat/search-index     5      314.5 MB

FINDINGS
  [HIGH] Duplicated postgres containers (2x) (est. savings: 256.0 MB)
  [HIGH] Spotlight indexing active on 2 worktree root(s) -> run `gov doctor --fix-hygiene`
```

On macOS, `gov doctor --fix-hygiene` (opt-in) creates `.metadata_never_index` and Time Machine exclusions on detected worktree roots.

### 3. Auto-detect your repo stack & wire T3 Code

Inside your application repository, preview what `gov` detects from `docker-compose.yml`, lockfiles, and project manifests:

```sh
gov init --dry-run  # preview detected services (multi-Postgres, ClickHouse, Valkey, Node, Python, Go, Rust, Rails)
gov init --t3       # writes gov.toml + a blocking T3 worktree creation action in t3.json
```

**Activate setup in T3 Code.** Review both files and ignore `.env.gov`. In **Settings → Projects → Actions**, import the scripts from `t3.json` or add `gov wt up` to the first worktree creation action. Disable async so setup finishes before the agent starts. Writing the file alone leaves existing project settings unchanged.

Create a worktree in T3 and check for its path in `gov wt list`. For a trusted checkout that missed setup, use the following commands.

```sh
gov wt exec --setup -- pytest      # provisions missing resources, then runs tests with the saved environment
gov wt list                        # inspects active checkout allocations and states
```

> Settlement in T3 Code preserves checkout data so reopening a thread or sharing a checkout across turns never drops a database. Destruction is always explicit (`gov wt down --destroy`) and blocked while active clients hold connections. See [docs/worktrees.md](docs/worktrees.md).

### 4. Track your own before-and-after metrics (local-only, opt-in)

```sh
gov history enable                 # stores 30 days of private daily aggregates in ~/.local/state/gov/history.json
gov history                        # last 7 UTC days (setup time, queue wait, pressure, swap, failures)
gov history --days 7 --offset 1    # compare consecutive complete weeks (--json for scripts/charts)
```

No telemetry is ever uploaded, and no command text, repository names, or secrets are stored. See [docs/history.md](docs/history.md).

---

## Command Tour

| Command | What it does |
| :--- | :--- |
| `gov doctor [--json] [--fix-hygiene]` | Read-only host audit attributing RAM/CPU by harness (`t3code`, `claude-code`, `codex`, `antigravity`, `cursor`), role, and worktree; detects duplicated containers and Spotlight/Time Machine indexing. |
| `gov top [--once]` | Live terminal UI grouped by worktree, harness, or role (`[s]` sort, `[g]` group, `[f]` filter, `[q]` quit). |
| `gov init [--dry-run] [--t3] [--force]` | Scans `docker-compose.yml`, `package.json`, `pyproject.toml`, `go.mod`, `Cargo.toml`, and `Gemfile` to scaffold a validated `gov.toml` (and optional `t3.json`). |
| `gov wt up \| exec \| env \| list \| down` | Manages per-checkout isolated resources backed by shared host services, serialized safely with a host lock and generation journal. |
| `gov history [enable\|disable\|clear]` | Opt-in 30-day host-local daily metrics with rolling comparison windows and JSON export. |
| `gov daemon start \| stop \| status \| run` | Optional local governor daemon (`~/.local/run/govd.sock`, mode `0600`) for RAM-aware command admission and memory pressure sampling. |
| `gov run --class=<name> -- <cmd>` | Runs a heavy workload inside its own `setpgid` process group under an optional `govd` lease (fails safely if a live daemon disconnects). |
| `gov reap [--apply]` | Dry-run inspection (or `--apply` cleanup) of orphaned `PPID=1` dev servers, browsers, and test runners. |
| `gov install --harness <name> --dry-run` | Optional harness hook / shim helper (not required for T3 Code worktree provisioning; inspect `--dry-run` first). |

---

## Pluggable Stack Support

`gov` manages shared services through a 5-verb `StackPlugin` contract driven declaratively by `gov.toml` — including multiple named instances (`type = "pg-template"` + `env_prefix`) and external `exec:` plugins in any language:

| Plugin | What it shares & isolates | Status |
| :--- | :--- | :--- |
| `pg-template` | 1× Postgres server → per-checkout `FILE_COPY` template clones + migration fingerprinting (supports multiple PG services via `env_prefix` / `db_prefix`) | **Verified on OrbStack** |
| `clickhouse-db` | 1× ClickHouse server → per-checkout database, scoped role, and `max_memory_usage` settings profile | Implemented; validate per project |
| `valkey-prefix` | 1× Valkey/Redis server → per-checkout ACL keyspace prefix (`~wt_<slug>:*`, supports multiple instances) | Implemented; validate per project |
| `cow-dir` | Lockfile-keyed dependency trees cloned via macOS APFS (`cp -Rc`) or Linux XFS/Btrfs (`--reflink=auto`) | Implemented; validate per project |
| `local-proxy` | Deterministic per-checkout port blocks and `*.localhost` routing | Implemented; validate per project |
| `compose-shared` | Starts only shared data-plane services from `docker-compose.yml` | Implemented; validate per project |
| `exec:` | Any executable speaking JSON on stdin/stdout for custom services (MySQL, Mongo, MinIO, etc.) | Implemented |

Ready-to-adapt starter configs live in [examples/](examples/):
[fullstack-monorepo](examples/fullstack-monorepo/gov.toml) · [nextjs-fastapi](examples/nextjs-fastapi/gov.toml) · [rails-postgres](examples/rails-postgres/gov.toml) · [rust-cargo](examples/rust-cargo/gov.toml) · [go-service](examples/go-service/gov.toml)

---

## Verified Local Benchmark

Rather than quoting hypothetical numbers, `t3-gov` ships reproducible local comparisons. Our first paired trial (`./scripts/bench-postgres.py`) creates two real Git worktrees with isolated databases on Docker/OrbStack and compares separate servers vs. one shared server across five matched runs:

| Median of 5 runs (16 GiB Mac, OrbStack) | Separate servers | Shared server (`gov wt`) |
| :--- | ---: | ---: |
| Postgres containers running | 2 | **1** |
| Isolated worktree databases | 2 | **2** |
| Container memory at readiness | 62.09 MiB | **33.76 MiB (-46%)** |
| Time to both verified readbacks | 4.04 s | **3.78 s** |

These are fresh, small databases — see [docs/benchmarks.md](docs/benchmarks.md) for every individual run, methodology, and limitations. Full multi-service and mixed-agent workload comparisons are next on the `v0.2` checklist.

---

## Roadmap

| Milestone | Focus | Status |
| :--- | :--- | :--- |
| **`v0.2` — One responsive T3 host** | Checkout-safe provisioning, multi-service stack validation, `gov history`, and real mixed-agent before/after benchmarks on one laptop | **In progress** (core lifecycle, Postgres proof & history landed on `main`) |
| **`v0.3` — One durable remote T3 environment** | Pinned Linux cloud host running the exact same `gov` + `t3 serve` over Tailscale, with persistent storage, stop/start, and vertical resize | Planned |
| **`v0.4` — Multi-host horizontal scaling** | Multiple independent T3 environments linked via native T3 pairing and peer delegation (no custom orchestrator unless native delegation hits a measured ceiling) | Planned |

---

## Documentation & Links

- **[Architecture](docs/architecture.md)** — Ownership boundaries, T3 Code `v0.1.16` lifecycle model, failure recovery, and cloud progression
- **[Worktree Setup Guide](docs/worktrees.md)** — Configuring `gov.toml`, `t3.json`, `gov wt exec`, and upgrading safely from `v0.1.0`
- **[Install Guide](docs/install.md)** — Prebuilt archives, SHA-256 verification, `install.sh`, `go install`, `.deb`/`.rpm`/`.apk`, and daemon upgrades
- **[Local History](docs/history.md)** — Privacy model, retention, and weekly comparison workflow
- **[Benchmarks](docs/benchmarks.md)** — Reproducible measurement protocol and published results
- **[Roadmap](docs/plan.md)** · **[v0.1.0 Architecture Review](docs/t3-workflow-review.md)** · **[Contributing](CONTRIBUTING.md)** · **[Security](SECURITY.md)** · **[MIT License](LICENSE)**
