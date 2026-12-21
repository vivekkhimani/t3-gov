# Roadmap

Start with [the design](architecture.md), [the release review](t3-workflow-review.md) and [measurement protocol](benchmarks.md). Check a milestone only after exercising its failure cases. Releases below are targets.

## v0.2 — One responsive T3 host

- [x] A. Generate blocking T3 setup, remove destructive settlement and avoid requiring global hooks. Validate all five examples and the generated snippet.
- [x] B. Reserve checkout identities and offsets before setup. Exercise colliding names, duplicate setup, partial failure, retries, config drift and explicit destruction. Run `go test -race ./cmd/gov ./internal/plugins`.
- [x] C. Protect Postgres allocations. Verify isolation, reuse, ownership refusal and active clients with disposable databases. Keep incompatible migration templates separate.
- [x] D. Require a grant after contacting govd. Test disconnects and remove implicit result sharing across checkouts. Run `go test ./cmd/gov ./internal/config ./internal/core`.
- [x] E. Disable unsafe prototype execution and shutdown defaults before any deployment. Verify cloud code stays out of gov.
- [x] F. Ship a reproducible local comparison with aggregate-only output. Run the benchmark from a clean checkout.
- [x] G. Record optional host-local daily history and export JSON. Verify concurrent writers, UTC windows, disable, clear and private output with `go test -race ./internal/history ./cmd/gov`.
- [x] Explain T3 action activation and support first use in trusted existing checkouts. Verify with `go test ./cmd/gov -run "TestExecSetup|TestInitT3Activation"`.
- [ ] Verify existing project action composition, setup failure, reactivation, provider switches, restricted launches and shared-child settlement inside real T3 clients.
- [ ] Prove compatible Compose reuse, port availability and application-level isolation for each additional supported service. Test reboot, path replacement and offline cleanup. Keep automatic destruction disabled until ownership and last use are verifiable.
- [ ] Compare the same mixed agent workload on the same laptop with and without sharing, then with optional runner limits. Publish results and regressions. Keep only mechanisms that improve a measured constraint.

## v0.3 — One durable remote T3 environment

- [ ] Build a pinned image with supervised boot and durable mounts. Verify provider access and private pairing from two devices.
- [ ] Stop, start, reboot and resize after draining. Confirm the same environment, thread history and data. Follow [cloud validation](cloud-host-validation.md).
- [ ] Repeat the local workload. Include setup delay, interaction latency and full cost per accepted result.

## v0.4 — Several independent environments

- [ ] Pair two hosts directly and link the source to the target. Exercise restricted setup, handoff and interrupted delegation without duplicate work.
- [ ] Compare equal aggregate capacity before increasing capacity. Report scaling efficiency and bottlenecks. No custom dispatch queue until native T3 delegation demonstrably limits useful work.

## Deferred

Automatic fleet placement, speculative cross-worktree result reuse, MCP multiplexing as a default, universal shell hooks and unverified automatic database deletion are outside the critical path. The original prototype plan is preserved in [v0.1.0](https://github.com/vivekkhimani/t3-gov/blob/v0.1.0/docs/plan.md).
