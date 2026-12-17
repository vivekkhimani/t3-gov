# Agent Skills for `t3-gov`

Canonical project skills live here in `.agents/skills/` (discovered automatically by
**Antigravity**, **Codex CLI**, **Cursor**, and **OpenCode**) and are symlinked into
`.claude/skills/` so **Claude Code** discovers the exact same set with zero file drift.

`CLAUDE.md`, `docs/architecture.md`, and `docs/plan.md` remain the authorities. Skills
teach *how* to execute within those rules and never override them.

## `t3-gov` House Skills

Written specifically for this repository (modeled on `seamind_learn`'s house-skills discipline):

| Skill | Use it to |
| :--- | :--- |
| `t3-gov-slice` | Implement a single vertical slice from `docs/plan.md` while enforcing `CLAUDE.md`'s 7 non-negotiables, the 5 contracts, and release gates |
| `t3-gov-review` | Staff-level diff/PR review checking what linters miss (plane separation, macOS/Linux OS invariants, anti-TOCTOU races, `setpgid` reaping, `<10ms` hook budget, security) |
| `t3-gov-research` | Read primary, version-matched docs (Go stdlib/modules via `gopls` & Context7, Darwin/Linux kernel docs, harness hook schemas, AWS Builders' Library) before designing |

## Vetted Third-Party Skills

Every third-party skill was read and vetted for alignment with `t3-gov`'s stdlib-first
Go architecture and zero-bloat principles. Exact upstream commits and hashes are pinned
in [`skills-lock.json`](../../skills-lock.json).

### Core Go Engineering (Releases 1–3)

| Skill | Upstream Source | Why it is here |
| :--- | :--- | :--- |
| `go` | `spf13/go-skills` | Idiomatic stdlib-first Go through Go 1.27, `go.mod` version-gating (`stdversion`), zero-value design, clean error handling |
| `go-release` | `spf13/go-skills` | Semver, GoReleaser, signed multi-arch binaries, Homebrew tap (Slice 13) |
| `golang-concurrency` | `samber/cc-skills-golang` | Goroutine lifecycles, channels vs mutexes/atomics, `errgroup`, `singleflight`, `goleak` (`govd` scheduler, IPC, reaper, watchdog, dedup, `mcp-mux`) |
| `golang-context` | `samber/cc-skills-golang` | Context propagation, deadlines, graceful daemon shutdown, `context.WithoutCancel` |
| `golang-testing` | `samber/cc-skills-golang` | Table-driven tests, `-race`, `-shuffle`, fuzzing, `goleak`, integration tests |
| `golang-performance` | `samber/cc-skills-golang` | Profiling (`pprof`), allocation discipline, `benchstat` (`<10ms` `PreToolUse` hook & `<1.5s` `gov doctor`) |
| `golang-safety` | `samber/cc-skills-golang` | Nil interfaces, slice aliasing, `int64→int32` truncation, defer-in-loop traps |
| `golang-security` | `samber/cc-skills-golang` | Command exec safety, path traversal, socket permissions, secrets hygiene, `gosec`, `govulncheck` |
| `golang-lint` | `samber/cc-skills-golang` | `.golangci.yml` setup and CI lint hygiene |
| `golang-gopls` | `samber/cc-skills-golang` | Semantic Go navigation, diagnostics, and refactoring via `gopls mcp` + `gopls-lsp` |

### Cloud, Infrastructure & Telemetry (Release 3 · Slices 10–12)

| Skill | Upstream Source | Why it is here |
| :--- | :--- | :--- |
| `terraform-skill` | `antonbabenko/terraform-skill` (imported from `seamind_learn`, v1.17.0) | Diagnose-first Terraform modules, blast radius, state, CI drift, secrets (`deploy/aws/terraform/`) |
| `aws-ami-builder` | `hashicorp/agent-skills` | Official HashiCorp Packer `amazon-ebs` Golden AMI builder (`deploy/aws/packer/t3-worker.pkr.hcl`) |
| `otel-collector` | `dash0hq/agent-skills` | OTel Collector pipelines, `memory_limiter`, `sending_queue.batch`, canonical OTLP components (`deploy/aws/otel/`). Note: `t3-gov` exports to CloudWatch + Langfuse/Grafana rather than Dash0 |

## Deliberately Not Imported (and Why)

- **`samber/golang-cli` & `spf13/cobra-viper`:** Default to Cobra + Viper. `cmd/gov` needs a **<10 ms** `PreToolUse` hook path and TOML-only config (`gov.toml`) without Viper's heavy dependency tree and startup overhead.
- **`samber/golang-error-handling`:** Promotes `samber/oops` for production error chains; `spf13/go` already covers idiomatic stdlib error wrapping (`%w`, `errors.Is`/`As`) without third-party error deps.
- **`samber/golang-dependency-injection`, `golang-graphql`, `golang-grpc`, `golang-samber-*`:** Enterprise service frameworks irrelevant to a single static systems binary.
- **`seamind_learn` app-stack skills (`fastapi`, `pydantic`, `ai-sdk`, `vercel-*`, `web-design-guidelines`, `accessibility`, `animate*`, `write-swift`, `seamind-*`):** Next.js/FastAPI/iOS app stack, not Go systems tooling.
- **`seamind_learn/security-review` & `docker-patterns` (ECC):** TypeScript/Next.js/Supabase/Solana and Node.js web-app Compose templates; superseded by `golang-security` and `t3-gov`'s shared data-plane architecture.
- **`seamind_learn/postgres` & `clickhouse-*`:** Application schema modeling and analytics query tuning; `t3-gov`'s `StackPlugin`s only execute small admin DDL (`CREATE DATABASE ... TEMPLATE ... STRATEGY = FILE_COPY`, `CREATE ROLE`, `SETTINGS PROFILE`) and `FOR UPDATE SKIP LOCKED` queue SQL.

## MCP Servers & Plugins

Aligned with `CLAUDE.md` #5 (**no always-on MCP token bloat**):

| Server / Plugin | Transport / Type | Status | Purpose |
| :--- | :--- | :--- | :--- |
| `gopls` (`gopls mcp`) | Local stdio MCP (T3 Code project MCP + `.mcp.json`) | **Enabled** | Official Go compiler-grade symbol search, workspace layout, package APIs, diagnostics, `govulncheck` |
| `context7` (`https://mcp.context7.com/mcp`) | Remote Streamable HTTP (0 local RAM) | **Enabled** | Version-accurate docs for Go libraries (Bubble Tea, `pgx`, TOML, AWS SDK v2, OTel), Terraform, Packer, Tailscale |
| `terraform` (`hashicorp/terraform-mcp-server`) | Local Docker stdio MCP (T3 Code project MCP) | **Disabled until Slice 10** | Official HashiCorp Terraform Registry & module docs — toggle on when starting Release 3 (`deploy/aws/terraform/`) so Releases 1–2 pay zero token/container overhead |
| `gopls-lsp@claude-plugins-official` | Claude Code native LSP (`.claude/settings.json`) | **Enabled** | Automatic compiler diagnostics on every Go edit in Claude Code |

- **Not added on purpose:** GitHub MCP (`gh` CLI is already authenticated and costs 0 always-on context tokens) and AWS MCP (no `dev-agents` AWS account until Slice 10).

## Maintaining Skills

- Keep third-party skills unmodified so upstream updates stay clean diffs; put any `t3-gov` override in `t3-gov-slice` or `t3-gov-review`.
- When adding a skill to `.agents/skills/<name>`, create the matching relative symlink in `.claude/skills/<name> -> ../../.agents/skills/<name>` and update `skills-lock.json` and this `README.md`.
- Note from `seamind_learn`: `npx skills` CLI 1.10 rewrites lockfiles and can blank hashes or drop upstream reference symlinks — inspect diffs carefully if using it, or update via `git clone --depth 1` + `cp -RL` and update `skills-lock.json`.
