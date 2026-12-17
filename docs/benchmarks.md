# How much work fits on one machine?

Start with a repeatable test, then measure real agent work separately. A server count is evidence of sharing. It does not measure developer productivity.

## Local comparison

Build with `make build` and run `scripts/bench-postgres.py --pairs 5` with Python 3.9+, Git and Docker on a disposable Docker host or local Docker engine with a cached Postgres image. The comparison uses two concurrent checkouts. Each writes an independent value, reads it back, and checks that the other checkout's data is absent. Compare separate fresh Postgres servers against a single fresh server with two gov-managed databases. Include startup and readiness, report cleanup failures and exclude image pulls. No model calls or application migrations are included.

For a post, pin the commit and image digest, disclose machine, RAM, OS, Docker settings and background activity. Alternate the order of the two cases. Publish every failure, median and spread across at least five pairs. Keep cold caches and warmed runs separate. Follow the explicit [uv benchmark caveats](https://github.com/astral-sh/uv/blob/main/BENCHMARKS.md) and [Hyperfine's warmup and export approach](https://github.com/sharkdp/hyperfine). Show a small example a reader can reproduce, as in [Turborepo's cache walkthrough](https://turborepo.com/docs/crafting-your-repository/caching).

## First local trial

18 December 2026 · [binary source](https://github.com/vivekkhimani/t3-gov/commit/bea982a) · macOS 26.6.2 arm64 · 16 GiB · OrbStack, Docker Server 29.4.0 · Postgres 17 Alpine. Other development sessions remained open. [Raw JSON lines](benchmarks/postgres-local.jsonl) include the image digest. Readiness time starts before container creation and ends after both readbacks. Memory is the sum of one Docker stats reading per running trial container at that point. It excludes the rest of the host and VM. No baseline was subtracted.

| Pair | First case | Separate MiB | Shared MiB | Separate seconds | Shared seconds |
| --- | --- | ---: | ---: | ---: | ---: |
| 1 | Separate | 97.26 | 34.10 | 3.999 | 4.622 |
| 2 | Shared | 62.57 | 34.37 | 4.164 | 3.755 |
| 3 | Separate | 61.74 | 33.76 | 4.036 | 3.777 |
| 4 | Shared | 62.09 | 33.61 | 3.920 | 3.685 |
| 5 | Separate | 61.84 | 33.62 | 4.263 | 3.806 |
| **Median** | | **62.09** | **33.76** | **4.036** | **3.777** |

All ten trials passed. The difference between memory medians was 28.33 MiB (45.6%). Shared setup took longer in pair one. The baseline created servers sequentially and started them in parallel. The shared case included template creation and gov provisioning. Five pairs with tiny databases cannot predict application startup speed, peak host RAM or agent capacity. Repeat with the [same script](../scripts/bench-postgres.py) and the actual project workload before generalizing.

## The actual productivity test

Preselect a fixed set of independent changes with hidden acceptance tests and the same review rubric. Freeze repo, provider, model, effort, prompt, tool permissions, time limit and retry budget. Randomize matched runs across fresh checkouts. Count a task only once after tests and review pass. Include failures, retries, queue time and human intervention. Sample repeated host snapshots with `gov version --json`. Keep raw diagnostics local. Never publish prompts, process arguments, checkout names or environment files.

| Question | Metric |
| --- | --- |
| How much useful work finished? | Unique accepted changes per elapsed wall hour, including startup and review |
| How much concurrency was sustainable? | Highest simultaneous agent count meeting a predeclared p95 interaction latency and acceptance-rate target with no host freezes, cross-writes or lost work |
| Was the machine usable? | p95 time from a fixed T3 client action to visible response, warning/critical pressure sample fraction, peak swap increase from starting value |
| What did sharing change? | Service count, peak aggregate container memory sampled at the same interval, time until both apps pass a database probe, leftovers after cleanup |
| Did the human benefit? | Active review and recovery minutes per accepted change, plus rejected or reworked changes |
| Was cloud capacity worth paying for? | Total compute, idle time, storage, network and model cost divided by accepted changes. Report zero completions as a failed run |
| Did extra hosts help? | Accepted changes per hour on N identical hosts divided by N times the single-host rate. Report absolute throughput too |

Start at one agent, then two and four. Stop at the first safety failure. Measure the existing project, shared services alone and runner limits separately. Compare laptop, one remote host and multiple hosts with the same workload and quota. Include an equal-cost comparison. Test device switching by resuming the same remote thread and recording reconnect time, lost context and duplicate execution. Treat cross-device access as a capability until its benefit is measured.

Lead with the smallest supported result. A useful first headline is “Two worktrees, one Postgres server, separate data.” Reserve claims about additional agents, faster delivery or fleet scale for the matched runs.
