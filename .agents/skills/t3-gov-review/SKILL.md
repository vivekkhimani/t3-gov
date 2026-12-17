---
name: t3-gov-review
description: >-
  Reviews a t3-gov diff, PR, or package at staff level — runs verification gates,
  then audits what linters miss: CLAUDE.md's 7 Core Non-Negotiables, Contract 1-5
  boundaries, macOS/Linux OS invariants, anti-TOCTOU concurrency and goroutine
  leaks, shell/socket security, <10ms hook latency, and test quality. Use when
  reviewing a slice, branch, or PR before merge.
---

# Reviewing `t3-gov` Code

Review on two axes: **does it satisfy the slice's acceptance criteria** (`docs/plan.md`),
and **does it hold `t3-gov`'s systems-engineering bar** (this checklist). Let gates
catch mechanical lint/race failures; spend review time on invariants gates cannot see.

## Procedure

1. **Read the slice spec** in `docs/plan.md` and state in one sentence what must be true.
2. **Run the gates** (`go test -race ./...`, `go vet ./...`, `golangci-lint run ./...`,
   cross-compile `darwin/arm64` + `linux/arm64`). Report failures by name; do not
   re-report raw lint lines as review commentary.
3. **Read the diff in dependency order:** contracts/types → `internal/osadapter` /
   `internal/config` → `internal/core` / `internal/telemetry` / `internal/plugins` /
   `internal/fleet` → `cmd/*` → tests → `docs/plan.md`.
4. **Walk the checklist below.** Every finding must include `file:line`, the rule
   violated, the concrete failure mode, and the smallest fix.

## Checklist: What Gates Do Not See

### 1. Core Non-Negotiables (`CLAUDE.md`)
- **No T3 duplication (#1):** Does anything reimplement threads, worktrees, checkpoints,
  or provider management instead of hooking into T3 primitives (`t3.json`, `/mcp`, `preview_*`)?
- **Plane separation (#2):** Does anything under `cmd/gov` or non-fleet `internal/`
  import `internal/fleet`, AWS SDKs, DynamoDB, or Terraform deps?
- **No `taskpolicy -b` (#3):** Any reference to `taskpolicy`, `PRIO_DARWIN_BG`, or
  macOS background I/O throttling is an immediate blocker.
- **<10 ms `PreToolUse` budget (#4):** Does `gov hook pre-tool` sleep, block, dial
  `govd.sock` on light commands, or pull heavy `init()` dependencies?
- **Zero always-on MCP bloat (#5):** Does any feature ask agents to call MCP tools
  before running shell commands?
- **Read-only Release 1 (#7):** In Slices 0–2, is there any `Kill`, `Signal`, container
  mutation, or unexpected disk write?
- **Slice scope:** Did the diff pull future slices forward or modify unrelated packages?

### 2. Concurrency, Lifecycle & Systems Correctness
- **Anti-TOCTOU admission:** Is RAM/slot checking + reservation performed atomically
  under one lock before replying `Granted`?
- **Goroutine exit paths:** Does every spawned goroutine respect `ctx.Done()` or a
  closed channel and terminate cleanly on daemon shutdown?
- **Process-group reaping:** Does `gov run` set `Setpgid: true` and does EOF on the
  lease socket send `SIGTERM` → grace period → `SIGKILL` to `-pgid` (negative PID)?
- **OS portability:** Are platform-specific syscalls cleanly isolated via `_darwin.go`
  and `_linux.go` build tags so `GOOS=linux` and `GOOS=darwin` both compile cleanly?
- **Numeric & nil safety:** Any unchecked `int64 → int32` truncation (PIDs/RSS bytes),
  typed-nil interfaces, nil map writes, or `defer` inside loops?

### 3. Security & Trust Boundaries
- **No shell injection:** Are worktree slugs, paths, DB names, and user commands
  passed safely (allowlisted identifier validation for SQL/ACL names; `exec.Command`
  arg slices instead of `sh -c`)?
- **Local IPC permissions:** Is `govd.sock` created with mode `0600` inside a user-owned
  directory (`~/.local/run`)?
- **Cloud zero-secret invariant (Release 3):** Do worker env vars, packer scripts, or
  Terraform outputs ever embed long-lived GitHub PATs, npm tokens, or LLM keys?

### 4. Tests & Verification
- Would every new test actually fail if the behaviour regressed?
- Are parsers tested against realistic recorded fixtures (edge cases: missing fields,
  zero swap, critical pressure, truncated output)?
- Are concurrent paths tested under `go test -race` without flaky `time.Sleep` barriers?
- Is `docs/plan.md` updated if the slice is complete?

## Report Format

```text
Verdict: ready | ready with nits | changes needed | blocked

Blocking
1. path/to/file.go:42 — <rule violated>. <Concrete failure mode>. <Smallest fix>.

Should fix
2. ...

Nits
3. ...

Checked and fine: plane separation, OS tags, race detector, <...>.
Not checked: <anything that could not be run locally and why>.
```
