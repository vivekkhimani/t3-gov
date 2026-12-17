# t3-gov

**Modular local resource governor (`govd`) and optional BYO-cloud fleet controller (`fleetd`) for [T3 Code](https://github.com/pingdotgg/t3code), Claude Code, Codex CLI, Antigravity, and Cursor.**

> Respects T3 Code's primitives. Never forks or fights the control surface. Works standalone on a single macOS/Linux laptop with zero cloud dependencies, and scales horizontally across AWS (or any cloud) using the exact same host binary.

---

## What Problem It Solves

1. **Local Laptop Freezes Across Parallel Coding Harnesses:** Running parallel git-worktree agents across T3 Code, Claude Code, Codex, Antigravity, and Cursor triggers `N × auto` test/build bursts, duplicated 10+ container Docker stacks, duplicated stdio MCP servers & language servers, port collisions, and unified-memory swap thrashing.
2. **Cloud Offload Without Fighting T3 Code:** T3 Code is intentionally a single-host server (`statev2.sqlite`, 1-hop peer links, OS-user shell). Scaling it across cloud machines requires fixed-size hosts with warm standbys, Tailscale E2EE networking, pull-based task leases, zero static secrets on workers, and PR-level cost telemetry.

---

## System Architecture

`t3-gov` is split into **three strictly decoupled planes**. Local laptop users run **Planes 1 & 2** (`cmd/gov`) with **zero cloud SDK imports**; **Plane 3** (`cmd/fleetd`) is completely optional and talks to `govd` only over its local status/lease socket.

```mermaid
flowchart TB
    subgraph P1["Plane 1 · Coding Harnesses & Transparent Entrypoints (Untouched T3 Primitives)"]
        direction LR
        H["T3 Code · Claude Code · Codex · Antigravity · Cursor"]
        T3JSON["Repo t3.json Lifecycle Hooks\nrunOnWorktreeCreate · stopOnSettle · runOnSettle"]
        HOOK["gov hook pre-tool\nunder 10ms classifier · zero LLM tokens"]
        OBS_CLI["gov doctor · gov top\nRead-only telemetry and live TUI"]
        RUN["gov run -- cmd\nsetpgid wrapper · holds lease socket"]
        MUX["gov mcp-mux\n1 shared backend per stdio MCP"]
        WT["gov wt up / down / env\nPer-worktree .env &amp; ports"]

        H -->|"PreToolUse JSON"| HOOK
        H -->|"Worktree events"| T3JSON --> WT
        H -.->|"Shared stdio MCP"| MUX
        HOOK -->|"Heavy cmd rewrite"| RUN
        HOOK -.->|"Light cmd pass-through (~4ms)"| H
    end

    subgraph P2["Plane 2 · Local Host Governor (govd) and Pluggable Stack Broker (Zero Cloud Deps)"]
        direction TB
        SOCK["Unix Domain Socket\n~/.local/run/govd.sock (0600 · NDJSON RPC)"]

        subgraph CORE["govd Core Engine (internal/core)"]
            direction LR
            SCHED["Admission and Anti-TOCTOU RAM Ledger\nWeighted FIFO · foreground boost · EMA RSS learner"]
            DEDUP["Identical-Run Dedup\n(tree_sha, cmd) stdout/exit fan-out"]
            REAP["setpgid Orphan Reaper\nSocket EOF -> SIGTERM -> 3s -> SIGKILL -pgid"]
            WATCH["Memory Watchdog and Hibernator\nSlot 1 normal · Slot 2+ throttle · idle TTL"]
            JOBS["POSIX Make Jobserver FIFO\nMAKEFLAGS token pool"]
        end

        subgraph OS["Contract 2 · OSAdapter (internal/osadapter)"]
            direction LR
            MAC["macOS (darwin)\nvm_stat · nice 10 · SIGSTOP/CONT\nAPFS cp -Rc · launchd\n(NEVER taskpolicy -b)"]
            LIN["Linux (linux)\n/proc/meminfo and PSI · cgroups v2\nXFS/Btrfs --reflink · systemd"]
        end

        subgraph STACK["Contract 3 · StackPlugins (gov.toml · built-in Go + exec plugins)"]
            direction LR
            DATA["Shared Data Plane (1x OrbStack/Docker)\npg-template (FILE_COPY under 200ms)\nclickhouse-db (2G cap) · valkey-prefix (ACLs)"]
            COW["cow-dir\nWarm lockfile-keyed\nnode_modules / .venv clones"]
            PROXY["local-proxy\nCollision-free ports\nWake-on-hit *.app.localhost"]
        end

        SOCK --> CORE
        WATCH --> OS
        COW --> OS
        WT --> STACK
    end

    subgraph TS["Tailscale WireGuard E2EE Mesh (Zero Inbound Cloud Ports)"]
        ACL["Tailscale ACLs: laptop and tag:t3-hub -> tag:t3-worker"]
    end

    subgraph P3["Plane 3 · Optional BYO-Cloud T3 Fleet (cmd/fleetd · Separate Binary)"]
        direction TB
        HUB["t3-hub (Always-On m8g.xlarge)\nt3 serve --tailscale-serve · fleetd hub autoscaler"]
        HP["Contract 4 · HostProvider\nAWS EC2 reference · Hetzner / GCP / SSH pluggable\nStart/Stop warm standbys ($0 off-hours)"]
        Q["Contract 5 · Pull WorkQueue and IdentityBroker\nDynamoDB / Postgres SKIP LOCKED\n1h GitHub App tokens · Bedrock IAM · Egress Proxy"]
        WORKERS["t3-worker-01..N (Nightly Packer Golden AMI · Terraform)\nIdentical govd + Linux OSAdapter + StackPlugins\nt3 serve + fleetd worker lease loop"]

        HUB -->|"1-hop /mcp peer link"| WORKERS
        HUB --> HP -->|"Wake / Stop / Spawn"| WORKERS
        WORKERS <-->|"Pull task lease when govd has headroom"| Q
    end

    subgraph BACK["Code Integration and FinOps Backplane"]
        direction LR
        GH["GitHub Branches -> PRs -> Parallel Merge Queue"]
        OTEL["OTel GenAI Collector -> CloudWatch Kill Switch\nand Langfuse / Grafana (Cost per Merged PR)"]
    end

    RUN <-->|"Persistent lease conn"| SOCK
    OBS_CLI -.->|"Direct scan or live snapshot"| SOCK
    P1 <-->|"Tailscale HTTPS"| TS <--> HUB
    WORKERS -->|"git push branch"| GH
    WORKERS --> OTEL
    HUB --> OTEL
```

### Runtime Command Flow (`<10ms` Hook to Lease & Reaping)

Governance runs transparently **below the LLM**—agents never burn tokens calling MCP tools before shell commands, and `PreToolUse` hooks never block or time out:

```mermaid
sequenceDiagram
    autonumber
    participant A as Coding Agent (T3 / Claude / Codex / Antigravity)
    participant H as gov hook pre-tool (under 10ms)
    participant R as gov run (setpgid wrapper)
    participant D as govd (~/.local/run/govd.sock)
    participant C as Heavy Child Tree (pytest / playwright / next)

    A->>H: PreToolUse JSON {"command": "..."}
    alt Light command (ls, rg, git, cat, jq)
        H-->>A: pass (~4ms, never dials govd.sock)
    else Duplicate docker compose up in managed repo
        H-->>A: redirect ("Use gov wt up / gov wt env")
    else Heavy command (pytest, tsc, eslint, playwright)
        H-->>A: rewrite -> "gov run --class=... -- cmd"
        A->>R: Executes rewritten command inside normal tool budget
        R->>D: AcquireLease (keeps Unix socket open)
        alt Identical read-only (tree_sha, cmd) already running
            D-->>R: DedupAttach -> streams live stdout/stderr and exit code
        else Queue busy or memory pressure critical
            D-->>R: Queued {pos, holder, eta_sec} (every 5s; foreground boosted)
        end
        D-->>R: Granted {run_id, tier, env_overrides, jobserver_fifo}
        R->>C: Spawn in own process group (Setpgid=true; nice 10 if Slot 2+)
        alt Normal completion
            C-->>R: Exit code + getrusage peak RSS
            R->>D: ReleaseLease (updates EMA RAM model and frees slot)
        else Ctrl-C, crash, or T3 thread interrupt
            R--xD: Socket closes (EOF)
            D->>C: SIGTERM -> 3s -> SIGKILL to -pgid (zero orphans)
        end
    end
```

---

## Component & Contract Map

The entire system communicates across **5 small, decoupled Go interfaces (~22 methods total)**:

| Contract | Package | Responsibility |
| :--- | :--- | :--- |
| **1. `HarnessAdapter`** | `internal/harness` | `<10ms` `PreToolUse` rewriter (`hook`, `run`) for Claude Code, Codex CLI (`execpolicy`), Antigravity, T3 Code (`t3.json`), and Cursor (`PATH` shims with `GOV_ACTIVE=1` guard). |
| **2. `OSAdapter`** | `internal/osadapter` | Isolates macOS (`vm_stat`, `memory_pressure`, `nice 10` + `SIGSTOP`/`SIGCONT`, APFS `cp -Rc`, `launchd`) vs. Linux (`/proc/pressure/memory`, `cgroups v2`, XFS/Btrfs `--reflink`, `systemd --user`). |
| **3. `StackPlugin`** | `internal/plugins` | Composable `gov.toml` plugins (`ensureShared`, `provision`, `env`, `hibernate`, `teardown`): `pg-template`, `clickhouse-db`, `valkey-prefix`, `cow-dir`, `local-proxy`, `compose-shared`, plus external `exec:` plugins. |
| **4. `HostProvider`** | `internal/fleet/hostprovider` | Plane 3 (`fleetd` only): `list`, `start`, `stop`, `spawn`, `terminate` for fixed-size warm-standby worker hosts (AWS EC2 reference; Hetzner/GCP/bare-metal pluggable). |
| **5. `WorkQueue` + `IdentityBroker`** | `internal/fleet/{queue,broker}` | Plane 3 (`fleetd` only): pull-based leases (DynamoDB / Postgres `SKIP LOCKED`) + short-lived 1h GitHub App tokens, Bedrock IAM, and host credential-brokering egress proxy. |

---

## Repository Layout

```text
t3-gov/
├── cmd/
│   ├── gov/                 # Single static binary (zero cloud SDKs): daemon, doctor, top, hook, run, wt, mcp-mux, install
│   └── fleetd/              # Optional cloud autoscaler + worker lease daemon (Plane 3)
├── internal/
│   ├── core/                # Admission queue, RAM ledger, dedup, jobserver, watchdog, reaper, hibernator, IPC
│   ├── config/              # gov.toml & user config parser + zero-alloc command classifier
│   ├── telemetry/           # Read-only process-tree scanner, harness/worktree attributor, waste auditor
│   ├── osadapter/           # Contract 2: darwin/ & linux/ implementations
│   ├── harness/             # Contract 1: claude, codex, antigravity, t3, cursor adapters & installer
│   ├── plugins/             # Contract 3: pg-template, clickhouse, valkey, cow-dir, proxy, compose, exec
│   ├── mcpmux/              # Shared stdio MCP multiplexer
│   └── fleet/               # Contracts 4–5: hostprovider, queue, identity broker
├── deploy/aws/              # Packer Golden AMI, Terraform starter module, OTel Collector & egress proxy
├── examples/                # Sample gov.toml + t3.json configs (seamind, rails, rust, nextjs)
├── .agents/skills/          # Curated Go, infra & repo skills (symlinked into .claude/skills/)
└── docs/
    ├── architecture.md      # Full architecture spec, T3 Code v0.1.16 alignment & exact Go contracts
    └── plan.md              # 3-Release, 14-slice vertical implementation plan
```

---

## Documentation & Agent Setup

- **[docs/architecture.md](docs/architecture.md)** — Full reconciled architecture, T3 Code v0.1.16 primitives & non-goals, exact Go contract signatures, macOS/Linux OS design, cloud security & OTel FinOps.
- **[docs/plan.md](docs/plan.md)** — Phased implementation plan broken into **3 Releases / 14 vertical slices** (starting with read-only `gov doctor` + `gov top`), each with exact file targets, acceptance criteria, and verification commands.
- **[examples/seamind.gov.toml](examples/seamind.gov.toml)** — Reference `gov.toml` for a multi-service Next.js + FastAPI + Postgres + ClickHouse + Valkey monorepo.
- **[CLAUDE.md](CLAUDE.md)** / **[AGENTS.md](AGENTS.md)** — Engineering rules and workflow for agents implementing slices in this repo.
- **[.agents/skills/README.md](.agents/skills/README.md)** — Curated Go, Terraform, Packer, OTel, and `t3-gov` agent skills + project MCP configuration (`gopls`, `context7`).

## Status

**Planning & agent tooling complete — ready for Slice 0 (Go repo bootstrap) and Release 1 (`gov doctor` + `gov top`).**
