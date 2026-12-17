# Architecture Specification — `t3-gov` (`govd` & `fleetd`)

> **Version:** 1.0 (Reconciled Baseline — Dec 2026)  
> **Targets:** T3 Code `v0.1.16+`, Claude Code, Codex CLI, Antigravity, Cursor · macOS (Apple Silicon / Intel) & Linux (AWS EC2 / BYO-Cloud)

---

## 1. Premise & Alignment with T3 Code Primitives

T3 Code (`pingdotgg/t3code`) is a single-host headless execution server (`apps/server`, local SQLite `statev2.sqlite`, Effect RPC `/ws`, OAuth `/mcp`) paired with thin Desktop/Web/Mobile clients. T3 explicitly treats OS sandboxing, local resource scheduling, shared dev-database brokerage, and cloud VM lifecycle as **non-goals**.

### What T3 Code Owns vs. What `t3-gov` Owns

| Area | T3 Code Native Primitive (`v0.1.16`) | `t3-gov` Responsibility |
| :--- | :--- | :--- |
| **Threads & Providers** | Threads, SQLite `statev2`, Claude/Codex/Antigravity/ACP providers, diffs, Git checkpoints (`refs/t3/*`) | **Untouched.** Never forked or duplicated. |
| **Worktrees** | `workspaceStrategy`, `t3.json` scripts (`runOnWorktreeCreate` + `async: false`, `stopOnSettle`, `runOnSettle`), `worktreeLayout` (`create`/`remove` with `T3_WORKTREE_*` env vars), **Settings → Worktrees** (custom location, auto-cleanup on merge/settle, **Labs → Fast worktree checkout** APFS CoW, sparse checkout) | Let T3 own worktree creation/GC & macOS APFS git checkout. `t3-gov` plugs into `runOnWorktreeCreate (async:false)` and `runOnSettle` for **DB cloning, CoW `node_modules`, ports, and wake-on-hit proxy**. |
| **Hooks & Provider Env** | No universal `PreToolUse` shell-rewriting hook (T3 delegates tool execution to provider CLIs and never edits their configs). Provides **Settings → Providers** per-instance `environment` vars + **`/etc/t3code/policy.json`** locking. | Use **T3 provider `environment`** (injects scoped `PATH` shims, `CLAUDE_CODE_USE_BEDROCK=1`, OTel vars, worker caps) + **thin `<10ms` `PreToolUse` hooks** per harness (covers standalone CLI sessions outside T3 & hardcoded paths like `.venv/bin/pytest`). |
| **MCP Servers** | **Settings → Tools** + **Labs → MCP Gateway** (shares OAuth & proxies MCP servers across T3's Claude/Codex/Antigravity sessions) | Use T3's MCP Gateway inside T3. `gov mcp-mux` targets **standalone CLI sessions outside T3** (or duplicated stdio command servers across harnesses). |
| **Local Host Load** | `t3_environment_read` (`machine.pressure.{memory,cpu,io,disk}`), **Settings → General → Background Activity** (`balanced`/`performance`/`battery-saver`), Linux `t3 service protect` (OOM shield) + UI top-offender warnings (read-only) | `govd` enforces RAM reservations, slot queues, dedup, jobserver, `nice 10`/`SIGSTOP` (macOS) / `cgroups v2` (Linux), `setpgid` reaping, and cross-harness visibility. |
| **Policy & Cost Guardrails** | **`/etc/t3code/policy.json`** (`t3 policy check/show`) locks `connect: false`, `allowedDrivers`, `CLAUDE_CODE_USE_BEDROCK=1`, `maxRuntimeMode`, `storageCleanup`, `telemetry: false`. **Settings → Providers → Compact idle threads** (*Before cache expires*) cuts prompt-cache misses. | Bake `/etc/t3code/policy.json` into the AWS Golden AMI so every worker enforces Bedrock, Tailscale-only (`connect: false`), and auto-cleanup by default. |
| **Observability** | Native OTLP export (**Settings → Maintenance → Diagnostics** or `T3CODE_OTLP_*_URL` + `T3CODE_OTLP_HEADERS` env vars for authenticated collectors) | Feed T3 + Claude Code + Codex OTLP streams into one node OTel Collector → CloudWatch + Langfuse/Grafana (**Cost per Merged PR**). |
| **Multi-Machine Links** | 1-hop non-transitive `/mcp` peer links (`t3 environment link`), `delegate_task(target.environmentId)`, Durable Workflows (`~/.t3/workflows/*.ts`), `PeerThreadRelay` | `fleetd` provisions fixed-size Tailscale hosts, auto-links each worker 1-hop to `t3-hub`, manages warm standbys & pull-based task leases. |
| **Browser & Mobile** | Built-in headless Chromium + `preview_*` SOCKS5 loopback tunnel (`target: {kind:'environment-port', port}`); `device_*` (`agent-device`) | `govd` assigns collision-free ports and caps concurrent Playwright suites (`browser-e2e: 1`). |
| **Networking** | `t3 serve --tailscale-serve` (WireGuard E2EE, 2 GiB attachments) + optional T3 Connect | **Default = Tailscale E2EE** for all hosts. T3 Connect strictly optional on `t3-hub` only (for phone push/webhooks). |
| **Secrets** | `request_secret`, 1Password `op://`, per-env MCP redaction | Dedicated cloud AWS account, 1h GitHub App tokens, Bedrock IAM / Credential-Brokering Egress Proxy. |

---

## 2. First-Principles Bottlenecks We Are Solving

1. **RAM freezes machines; CPU only slows them down.** Once anonymous RAM exceeds physical unified memory on macOS, memory compression + NVMe swap collide with concurrent build I/O on the same APFS volume → UI freeze.
2. **Steady-state RAM waste is duplicated long-lived processes:**
   - Per-session stdio MCP servers (3–4× RAM waste across standalone harnesses).
   - Per-worktree language servers (`tsserver` ~2–5.6 GB each; `pyright` workspace mode ~1.5–3 GB).
   - Per-worktree dev servers (`next dev`, `uvicorn`) left running after turns finish.
   - Per-worktree Docker Compose stacks (e.g., multi-service monorepos spawning 10+ containers with hardcoded ports and hundreds of Postgres migrations).
3. **Peak spikes are multiplicative `N × auto` bursts:** 4 parallel agents running `pytest -n auto`, `eslint` (`NODE_OPTIONS=4096`), `tsc`, or Playwright simultaneously spawn 40+ heavy workers. Because agents spend most wall-clock time waiting on LLM responses, serializing/shaping bursts costs virtually zero end-to-end throughput while preventing thrashing.
4. **Cloud throughput is bounded by the merge queue, not just compute:** A serial 1-PR merge queue (~4.5 PRs/hr on large repos) saturates at ~12 busy agents (~2 hosts). Cloud scaling must stay aligned with CI/merge-queue parallelism.

---

## 3. System Topology

```mermaid
flowchart TB
    subgraph Local["Local Laptop (macOS — Works Standalone, Zero Cloud Deps)"]
        H["T3 Desktop / Claude Code / Codex / Antigravity / Cursor"]
        CLI["gov CLI (<10ms PreToolUse rewriter · gov run · gov wt · gov doctor · gov top)"]
        GOV["govd Daemon (~/.local/run/govd.sock)\nAdmission · RAM Ledger · Dedup · Jobserver · nice 10/SIGSTOP · setpgid Reaper · mcp-mux"]
        PLUG["StackPlugins (gov.toml)\n1x OrbStack Data Plane · APFS CoW node_modules · *.app.localhost Proxy"]
        H --> CLI <--> GOV <--> PLUG
    end

    subgraph Tailnet["Tailscale WireGuard E2EE Mesh (Zero Inbound AWS Ports)"]
        TS["Tailscale ACLs: laptop & tag:t3-hub -> tag:t3-worker"]
    end

    subgraph Cloud["Optional Cloud Fleet (AWS Account: dev-agents / BYO-Cloud)"]
        HUB["t3-hub (Always-On m8g.xlarge)\nt3 serve --tailscale-serve + fleetd autoscaler"]
        Q["Pull WorkQueue (DynamoDB / Postgres SKIP LOCKED)\n+ IdentityBroker (GitHub App 1h · Bedrock IAM · Egress Proxy)"]
        W1["t3-worker-01..N (Fixed-Size 16-32 vCPU · Nightly Golden AMI)\nIdentical govd + StackPlugins (Linux PSI/cgroups/XFS) + t3 serve"]
        HUB -->|"1-hop /mcp peer link"| W1
        HUB -->|"HostProvider.start/stop warm standby"| W1
        W1 <-->|"Pull task lease when govd has headroom"| Q
    end

    subgraph Git["Code Integration & Telemetry Backplane"]
        GH["GitHub Branches -> PRs -> Parallel Merge Queue -> main"]
        OBS["OTel GenAI -> CloudWatch Alarms + Langfuse/Grafana (Cost per PR)"]
    end

    Local <--> TS <--> HUB
    W1 -->|"git push branch"| GH
    W1 --> OBS
    HUB --> OBS
```

---

## 4. The Five Decoupled Contracts

Every layer communicates strictly across these five small interfaces (~22 methods total):

### Contract 1: `HarnessAdapter` (2 CLI Verbs)
Translates any coding harness into uniform `gov` invocations with zero LLM round-trips:
```go
// Hook stdin/stdout JSON contract — MUST finish in <10ms
type HookRequest struct {
    Harness   string `json:"harness"`    // "claude" | "codex" | "antigravity" | "cursor"
    SessionID string `json:"session_id"`
    CWD       string `json:"cwd"`
    Command   string `json:"command"`
}

type HookResponse struct {
    Action         string `json:"action"`                    // "pass" | "rewrite" | "redirect"
    RewrittenCmd   string `json:"rewritten_cmd,omitempty"`   // "gov run --class=... -- <cmd>"
    RedirectReason string `json:"redirect_reason,omitempty"` // e.g., duplicate `docker compose up`
}
```
- **Claude Code:** `PreToolUse` on `Bash` → `{"updatedInput": {"command": ...}}`.
- **Codex CLI:** `PreToolUse` → `{"hookSpecificOutput": {"permissionDecision": "allow", "updatedInput": {"command": ...}}}` + generated `.codex/rules/gov.rules` `execpolicy`.
- **Antigravity:** `PreToolUse` on `run_command` → `{"decision": "allow", "overwrite": {"CommandLine": ...}}`.
- **T3 Code:** No universal `PreToolUse` shell-rewriting hook exists in T3 Code (verified in `managed-policy.md`: provider CLI restrictions live in each CLI's own settings). Instead, leverage **three** native T3 seams:
  1. `t3.json` `scripts`: `runOnWorktreeCreate` with **`async: false`** (blocks agent Turn 1 until `gov wt up` finishes cloning DBs/ports/`.env`), `stopOnSettle: true` (kills dev-server terminals on settle), and `runOnSettle: true` (runs `gov wt down` serially across the server).
  2. `t3.json` `worktreeLayout` (`create`/`remove`) when custom multi-repo layout is needed (receives `T3_PROJECT_ROOT`, `T3_WORKTREE_ROOT`, `T3_WORKTREE_PROJECT_PATH`, `T3_WORKTREE_BRANCH`, `T3_WORKTREE_BASE`, `T3_WORKTREE_REPOSITORIES`).
  3. **Settings → Providers** instance `environment` (or `/etc/t3code/policy.json` `limits.providers.instances.<driver>.environment`) to inject `PATH=~/.local/share/gov/shims:$PATH`, `CLAUDE_CODE_USE_BEDROCK=1`, and OTel env vars into every T3-spawned provider automatically.
- **Cursor / Subshells / Makefiles:** Scoped `PATH` shims (`~/.local/share/gov/shims`, guarded by `GOV_ACTIVE=1` sentinel) also injected via T3 provider `environment`.

### Contract 2: `OSAdapter` (4 Verbs)
Isolates all macOS vs. Linux differences behind one internal Go package (`internal/osadapter`):
```go
type MemoryPressure string // "normal" | "warn" | "critical"
type ThrottleTier   string // "normal" | "background" | "pause" | "resume"

type OSAdapter interface {
    MemoryState(ctx context.Context) (MemorySnapshot, error)
    // macOS: vm_stat + memory_pressure | Linux: /proc/meminfo + /proc/pressure/memory

    ApplyThrottle(pgid int, tier ThrottleTier) error
    // macOS: nice 10 ("background"), SIGSTOP ("pause"), SIGCONT ("resume") — NEVER taskpolicy -b!
    // Linux: cgroups v2 cpu.weight + memory.high + cgroup.freeze

    CowClone(src, dst string) error
    // macOS: APFS clonefile (cp -Rc) | Linux: XFS/Btrfs reflink (cp -a --reflink=auto)

    InstallService(spec ServiceSpec) error
    // macOS: launchd LaunchAgent | Linux: systemd --user (+ linger)
}
```

### Contract 3: `StackPlugin` (5 Verbs)
Driven declaratively by a repo's `gov.toml` (built-in Go plugins OR any external executable speaking JSON on stdin/stdout):
```go
type StackPlugin interface {
    Name() string
    EnsureShared(ctx context.Context, cfg PluginConfig) error
    Provision(ctx context.Context, wt WorktreeRef) (ProvisionResult, error)
    Env(ctx context.Context, wt WorktreeRef) (map[string]string, error)
    Hibernate(ctx context.Context, wt WorktreeRef) error
    Teardown(ctx context.Context, wt WorktreeRef) error
}
```
Built-in composable plugins:
- `pg-template`: Ensures 1× Postgres, refreshes pre-migrated template DB on migration hash change, runs `CREATE DATABASE <wt> TEMPLATE <tpl> STRATEGY = FILE_COPY` (<200 ms, 0 extra disk on CoW FS).
- `clickhouse-db`: Ensures 1× ClickHouse (with sandbox `nofile` rlimits), creates `wt_<slug>` DB + scoped role + `SETTINGS PROFILE` (`max_memory_usage = 2G`).
- `valkey-prefix`: Ensures 1× Valkey, creates `ACL SETUSER wt_<slug> ~wt_<slug>:*`, emits `VALKEY_KEY_PREFIX`.
- `cow-dir`: Clones warm dependency dirs (`node_modules`, `.venv`, etc.) via `OSAdapter.CowClone` keyed on lockfile SHA.
- `local-proxy`: Allocates deterministic port blocks, registers `https://<slug>.<app>.localhost` in Caddy / `portless`, auto-wakes hibernated dev servers on first HTTP request.
- `docker-compose-shared`: Boots only the shared data-plane subset of a repo's `docker-compose.yml` and registers a redirect rule blocking redundant per-worktree `docker compose up`.

### Contract 4: `HostProvider` (5 Verbs — Plane 3, `fleetd` Only)
```go
type HostProvider interface {
    List(ctx context.Context) ([]Host, error)
    Start(ctx context.Context, hostID string) error          // Wake stopped warm-standby (~25s)
    Stop(ctx context.Context, hostID string) error           // $0 compute off-hours, preserves disk/caches
    Spawn(ctx context.Context, spec HostSpec) (Host, error)  // Golden AMI -> Tailscale + 1-hop T3 Hub
    Terminate(ctx context.Context, hostID string) error      // Drain leases, unlink peer, destroy VM
}
```
AWS EC2 is the reference implementation (`internal/fleet/hostprovider/aws`); Hetzner, GCP, DigitalOcean, or bare-metal SSH can be added in ~150 LOC without touching `fleetd` core.

### Contract 5: `WorkQueue` (4 Verbs) + `IdentityBroker` (2 Verbs)
```go
type WorkQueue interface {
    Enqueue(ctx context.Context, task TaskSpec) (string, error)
    Claim(ctx context.Context, hostID string, ttl time.Duration) (*TaskLease, error)
    Heartbeat(ctx context.Context, leaseID string, ttl time.Duration) error
    Complete(ctx context.Context, leaseID string, outcome TaskOutcome) error
}

type IdentityBroker interface {
    MintGitToken(ctx context.Context, repo string, ttl time.Duration) (string, error) // GitHub App 1h token
    EgressProxyEnv(ctx context.Context, wt WorktreeRef) (map[string]string, error)    // Dummy tokens + HTTPS_PROXY
}
```
- **AWS backend:** DynamoDB conditional-put leases + GitHub App Secrets Manager private key + Bedrock IAM / Envoy egress proxy.
- **Self-hosted backend:** Postgres `FOR UPDATE SKIP LOCKED` + Infisical/Envoy proxy.

---

## 5. IPC Protocol & Core `govd` Mechanics

### Local Socket Protocol (`~/.local/run/govd.sock`)
Newline-delimited JSON RPC. Crucially, **`AcquireLease` keeps the Unix socket open for the entire lifetime of `gov run`**:
1. Client sends `AcquireLease { wt, harness, session_pid, class, cmd, tree_sha, est_ram_mb }`.
2. Daemon checks **identical-run deduplication**: if an identical read-only `(tree_sha, cmd)` is already running, daemon replies `DedupAttach { run_id }` and mirrors stdout/stderr + exit code to the second caller.
3. Otherwise daemon checks `(class_slots, reserved_ram + live_rss <= max_ratio * total_ram, memory_pressure != critical)`.
   - If busy: streams `Queued { position, holder_wt, eta_sec }` every 5s (foreground session jumps ahead of background sessions).
   - When admitted: atomically adds `est_ram_mb` to reservation ledger and replies `Granted { run_id, tier, env_overrides, jobserver_fifo }`.
4. `gov run` creates a new process group (`setpgid`), registers `pgid` with `govd`, applies `nice 10` if `tier == "background"`, injects `MAKEFLAGS=--jobserver-auth=fifo:...` and any flag rewrites (e.g., `-n auto → -n 2`), and executes the command.
5. On normal exit: `gov run` reports exit code + `getrusage` peak RSS → `govd` updates its EMA RAM estimate for that command class and releases the slot.
6. On crash, `Ctrl-C`, or T3 thread interrupt: the Unix socket closes (EOF) → `govd` immediately sends `SIGTERM` → 3s → `SIGKILL` to **`-pgid`**, wiping every child Chromium/Node/pytest process.

---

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

    A->>H: PreToolUse JSON command payload
    alt Light command (ls, rg, git, cat, jq)
        H-->>A: pass (~5ms, never dials govd.sock)
    else Duplicate docker compose up in managed repo
        H-->>A: redirect (Use gov wt up / gov wt env)
    else Heavy command (pytest, tsc, eslint, playwright)
        H-->>A: rewrite to gov run --class=... -- cmd
        A->>R: Executes rewritten command inside normal tool budget
        R->>D: AcquireLease (keeps Unix socket open)
        alt Identical read-only (tree_sha, cmd) already running
            D-->>R: DedupAttach -> streams live stdout/stderr and exit code
        else Queue busy or memory pressure critical
            D-->>R: Queued pos, holder, eta_sec (every 5s, foreground boosted)
        end
        D-->>R: Granted run_id, tier, env_overrides, jobserver_fifo
        R->>C: Spawn in own process group (Setpgid=true, nice 10 on Slot 2+)
        alt Normal completion
            C-->>R: Exit code + getrusage peak RSS
            R->>D: ReleaseLease (updates EMA RAM model and frees slot)
        else Ctrl-C, crash, or T3 thread interrupt
            R--xD: Socket closes (EOF)
            D->>C: SIGTERM -> 3s -> SIGKILL to -pgid (zero orphans)
        end
    end
```

## 6. Cloud Coordination, Security & FinOps Rules

1. **Hub-Mediated Horizontal Coordination (Never Worker-to-Worker Mesh):**
   - Workers link 1-hop to `t3-hub` over Tailscale HTTPS (`tag:t3-hub` → `tag:t3-worker`).
   - Multi-step cross-worker pipelines run on `t3-hub` (T3 Durable Workflows + `t3_submit_output`) and pass code strictly via Git branches (`baseRef: "origin/<branch>"`).
   - If mid-flight cross-worker messaging is ever needed, host **one** coordination MCP server on `t3-hub` (`O(N)` connections) rather than `O(N²)` peer links.
2. **Zero Long-Lived Secrets on Cloud Workers:**
   - Dedicated non-prod AWS account (`dev-agents`), IMDSv2 hop-limit=1, zero access to staging/prod Terraform apply roles or customer data.
   - Claude via Bedrock IAM role (file quota increase Day 1—new accounts start at 0) or AI Gateway; Codex/Antigravity/private registries (`PRIVATE_REGISTRY_TOKEN`) via host Credential-Brokering Egress Proxy.
   - GitHub via 1-hour repo-scoped GitHub App installation tokens.
3. **Observability & Runaway Circuit Breakers:**
   - Claude Code (`CLAUDE_CODE_ENABLE_TELEMETRY=1`), Codex (`[otel]`), and T3 emit OTel GenAI (`gen_ai.*`) tagged with `(environment_id, thread_id, git_branch, worktree)`.
   - Collector fans out to CloudWatch (alarms + kill switch) and Langfuse v3 / Grafana (**True Total Cost per Merged PR** = LLM tokens + EC2 compute).
   - Hard stops on stuck loops (`inference_calls : tool_calls` spike), per-thread USD ceiling, and max 2 CI retry rounds.

---

### Recommended Native T3 Code Settings Baseline (Configure Once Before Running `t3-gov`)

| Setting Path in T3 Code | Local Mac Recommended Value | AWS Cloud Worker (`/etc/t3code/policy.json`) |
| :--- | :--- | :--- |
| **Worktrees → Location** | Single dedicated folder (e.g. `~/worktrees`) so one Spotlight + Time Machine exclusion covers all worktrees | Local XFS `reflink=1` NVMe/gp3 mount (`/var/lib/t3/worktrees`) |
| **Worktrees → Cleanup** | Auto-delete on merged PR + settled (`0` days) + deleted threads | **Locked on** (`storageCleanup` + `worktreeCleanup`) so disks never fill |
| **Labs → Fast worktree checkout** | **On** (macOS APFS CoW git checkout; `gov` only CoW-clones ignored dirs like `node_modules`) | N/A (Linux uses XFS `reflink=1` via `gov` `cow-dir`) |
| **Labs → MCP Gateway** | **On** (shares OAuth & MCP servers across all T3 agents) | **On** |
| **Providers → Compact idle threads** | **When you return** (or *Before cache expires* for API/Bedrock) | **Before the cache expires** (5-min Bedrock cache — major cost saver) |
| **Providers → Instance Environment** | Prepend `~/.local/share/gov/shims` to `PATH` | Lock `CLAUDE_CODE_USE_BEDROCK=1`, `CLAUDE_CODE_ENABLE_TELEMETRY=1`, `T3CODE_OTLP_*_URL` + `T3CODE_OTLP_HEADERS` |
| **General → Background Activity** | `balanced` (or `battery-saver` on battery) | `performance` |
| **Remote / Connect** | Tailscale primary (T3 Connect optional on Hub only) | **Locked `connect: false`** on workers; Tailscale-only + `t3 service protect` |

---

## 7. Repository Layout

```text
t3-gov/
├── cmd/
│   ├── gov/                 # Single binary: daemon, doctor, top, hook, run, wt, mcp-mux, install
│   └── fleetd/              # Optional cloud autoscaler + worker lease daemon (Plane 3)
├── internal/
│   ├── core/                # Admission queue, RAM ledger, dedup, jobserver, watchdog, reaper, IPC
│   ├── config/              # gov.toml & user config parser + command classifier
│   ├── telemetry/           # Process-tree scanner, harness/worktree attributor, waste analyzer
│   ├── osadapter/           # Contract 2: darwin/ & linux/ implementations
│   ├── harness/             # Contract 1: claude, codex, antigravity, t3, cursor adapters & installer
│   ├── plugins/             # Contract 3: pg-template, clickhouse, valkey, cow-dir, proxy, compose, exec
│   ├── mcpmux/              # Shared stdio MCP multiplexer
│   └── fleet/               # Contracts 4-5: hostprovider/{aws,...}, queue/{dynamodb,postgres}, broker
├── deploy/
│   └── aws/                 # Packer Golden AMI + Terraform starter module for T3 Cloud Fleet
├── examples/                # Sample gov.toml + t3.json configs (fullstack-monorepo, rails, rust, nextjs, go)
├── skills/
│   └── local-resources/     # Tiny ~25-line progressive-disclosure SKILL.md
└── docs/
    ├── architecture.md      # This document
    └── plan.md              # 3-Release, 14-slice implementation plan
```
