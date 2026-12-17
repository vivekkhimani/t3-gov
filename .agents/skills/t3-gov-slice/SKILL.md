---
name: t3-gov-slice
description: >-
  Executes one vertical slice of t3-gov from docs/plan.md — enforces CLAUDE.md's
  7 Core Non-Negotiables, the 5 contracts in docs/architecture.md, stdlib-first Go
  conventions, race-clean tests, and slice sign-off. Use when implementing a new
  slice, scaffolding a package, or planning the next deliverable in t3-gov.
---

# Implementing a `t3-gov` Vertical Slice

`CLAUDE.md`, `docs/architecture.md`, and `docs/plan.md` are the authorities. This
skill turns them into a repeatable build loop without pulling future slices forward.

## Pre-Flight (Before Writing Code)

1. **Read the slice spec** in `docs/plan.md`: exact target files, acceptance criteria,
   and verification commands. Scope the commit/PR strictly to **one slice**.
2. **Locate the contract boundary** in `docs/architecture.md` §4 (`HarnessAdapter`,
   `OSAdapter`, `StackPlugin`, `HostProvider`, `WorkQueue` + `IdentityBroker`).
   Keep package boundaries one-way: `cmd/*` → `internal/*`; never let `cmd/gov`
   import `internal/fleet` or any cloud SDK (`CLAUDE.md` #2).
3. **Check whether research is needed** (`t3-gov-research`): any new macOS/Linux
   OS primitive (`vm_stat`, `memory_pressure`, `launchd`, `clonefile`, Linux PSI,
   `cgroups v2`), harness hook JSON schema, or AWS/Tailscale API should be checked
   against current primary docs before coding.
4. **Use `gopls` first** (`golang-gopls`) once `go.mod` exists: call `go_workspace`
   and `go_search` before editing existing packages so interface implementations
   and references stay exact.

## Implementation Guardrails

- **Stdlib-first, minimal deps:** Avoid heavy frameworks (no Viper, no DI containers,
  no ORM). Keep `cmd/gov` startup fast — `gov hook pre-tool` has a **<10 ms p99**
  end-to-end budget (`CLAUDE.md` #4) and light commands must never dial `govd.sock`.
- **Platform isolation:** All macOS vs. Linux syscalls, `/proc`, `vm_stat`,
  `launchd`/`systemd`, `cp -Rc`/`--reflink`, and throttling live behind
  `internal/osadapter` using Go build tags (`_darwin.go`, `_linux.go`).
  - macOS throttling is strictly `nice 10` (overflow) + `SIGSTOP`/`SIGCONT`
    (critical memory pressure) — **never `taskpolicy -b`** (`CLAUDE.md` #3).
- **Release 1 is strictly read-only** (`CLAUDE.md` #7): Slices 0–2 must never
  kill, pause, signal, or mutate any process, container, or user file.
- **Process-group & socket hygiene:**
  - `govd.sock` is mode `0600`, handles stale-socket recovery on startup, and uses
    newline-delimited JSON with persistent connections for lease lifetimes.
  - `gov run` isolates children with `SysProcAttr{Setpgid: true}` and reaps `-pgid`.
  - Pass arguments as `exec.CommandContext(ctx, bin, args...)` — never interpolate
    untrusted paths/slugs into `sh -c`.
- **Testing discipline:**
  - Prefer stdlib `testing` with table-driven tests and `t.Run`.
  - Inject clocks, filesystems, command runners, and `OSAdapter` fakes so unit
    tests run deterministically on both macOS and Linux.
  - Use fixture outputs (recorded `vm_stat`, `ps`, `/proc/meminfo`, hook JSON
    goldens) to test parsers without relying on live host state.
  - Add goroutine-leak checks (`goleak` or explicit WaitGroup shutdown assertions)
    for every daemon/IPC/watchdog goroutine.

## Verification & Sign-Off (Before Reporting Done)

Run every gate that applies to the repo state and report exact results:

```bash
go test ./...
go test -race ./...
go vet ./...
golangci-lint run ./...
```

Plus slice-specific checks:
- **Plane separation gate:** verify `go list -deps ./cmd/gov` contains zero AWS/cloud/Terraform packages.
- **Cross-compile gate:** `GOOS=linux GOARCH=arm64 go build ./cmd/gov` and `GOOS=darwin GOARCH=arm64 go build ./cmd/gov`.
- **Slice verification command:** run the CLI acceptance command listed in `docs/plan.md`.
- **Plan update:** check off the completed slice (`- [x]`) in `docs/plan.md` in the same commit.
