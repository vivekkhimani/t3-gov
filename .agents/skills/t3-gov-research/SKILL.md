---
name: t3-gov-research
description: >-
  Researches primary, version-matched documentation and systems prior art before
  designing a t3-gov mechanism — Go stdlib and module APIs, macOS Darwin and Linux
  kernel interfaces, T3 Code / harness hook contracts, database cloning primitives,
  and AWS / Tailscale cloud architecture. Use when designing a new slice mechanism,
  choosing a Go library, verifying OS or harness hook behavior, or planning Release 3
  cloud infrastructure.
---

# Research Before Designing in `t3-gov`

Two questions come before designing any non-trivial mechanism:

1. **What do the primary docs say for the exact versions we target?** (Go floor in
   `go.mod`, macOS Darwin / Linux kernel version, T3 Code `v0.1.16+`, harness hook
   JSON schemas, Postgres/ClickHouse/Valkey versions, AWS/Terraform providers.)
2. **How do proven systems solve this failure mode?** (Process supervision, anti-TOCTOU
   resource admission, POSIX jobservers, lease-based work queues, credential-brokering
   egress proxies.)

Scale research to the change: straightforward implementation of an already-specified
slice needs no external research; a new OS syscall, harness hook schema, plugin
protocol, or AWS architecture needs primary sources verified first.

## Source Priority Order

1. **In-repo authorities first:** `CLAUDE.md`, `docs/architecture.md`, `docs/plan.md`,
   `examples/fullstack-monorepo/gov.toml`, and `go.mod` (exact Go floor and module versions).
2. **Compiler & version-matched docs:**
   - Use `gopls` (`go_package_api`, `go_hover`) for packages already in `go.mod`.
   - Use **Context7 MCP** (`resolve-library-id` → `query-docs`) for current Go
     libraries (Bubble Tea, `pgx`, TOML, AWS SDK v2, OTel Go), Terraform AWS provider,
     Packer HCL, and Tailscale docs.
3. **OS & systems primary sources:**
   - **macOS:** `man vm_stat`, `man memory_pressure`, `man launchd.plist`,
     `man clonefile`, `man setpgid`, Apple Darwin open-source headers.
   - **Linux:** Kernel docs for `/proc/pressure/memory` (PSI), `cgroups v2`
     (`cpu.weight`, `memory.high`, `cgroup.freeze`), `systemd.service`, XFS/Btrfs
     `ioctl_ficlone` / `cp --reflink=auto`.
   - **POSIX/GNU:** GNU Make POSIX FIFO jobserver specification (`--jobserver-auth=fifo:`).
4. **Harness & T3 Code contracts:**
   - Verify exact `PreToolUse` JSON stdin/stdout schemas against live installed CLIs
     (`claude`, `codex`, `antigravity`) or current official docs — hook schemas evolve
     fast; never guess field names from memory.
5. **Cloud & distributed systems (Release 3):**
   - AWS Service User Guides & Quotas (Bedrock Claude quotas, EC2 IMDSv2, DynamoDB
     conditional writes).
   - **Amazon Builders' Library** (timeouts/retries, lease/leader election, load
     shedding, fairness).
   - Tailscale ACLs, ephemeral OAuth keys, and `tailscale serve` docs.

## Rules

- Always record the **version or date** of any external behavior you rely on.
- Never assume an undocumented harness flag or hook field works — verify with a
  minimal command or golden fixture test.
- Never cite a doc or behavior you did not directly read or test.
