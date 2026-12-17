# T3 environments and worktree resources

The goal is to finish more verified work on a responsive machine. T3 owns the agent, thread, checkout and remote connection. gov prepares resources the project needs in that checkout. See the [roadmap](plan.md) for delivery status and the [v0.1.0 review](t3-workflow-review.md) for failures reproduced before the redesign.

## 1. What owns what

| Lifetime | Example | Authority |
| --- | --- | --- |
| Environment | Machine identity, client sessions, threads, native workflow concurrency | T3 server |
| Host and project | Compatible Postgres server, shared cache or dependency store | Project owner chooses what to share. gov checks availability |
| Checkout generation | Database, key namespace, port allocation and private environment file | Local gov state |
| Thread | Dev terminal, browser preview | T3 project action |
| Expensive operation | Test workers or build | Native runner limits first, optional local admission |
| Turn or provider session | Prompt, approval, cancellation, model switch | T3 and the selected harness |

A single checkout can serve several threads, and one thread can span several provider sessions. A resource allocation survives both. A clean Git revision alone cannot identify an execution environment.

## 2. Lifecycle on T3 Code v0.1.16

| Event | Integration and response |
| --- | --- |
| Project opens or existing checkout is reused | No guaranteed create event. An owner can run setup manually. Validate readiness before starting the app |
| New worktree | Compose setup into the first effective project action with `runOnWorktreeCreate` and `async: false`. Wait for required services. Verify setup succeeded in the app entrypoint |
| Turn begins, finishes, waits for input, stops or fails | No project action required. Release only the finished process's reservation. Keep services and data |
| Fork, side chat, provider-native child or delegated agent | Reuse an existing checkout allocation. An isolated checkout gets its own allocation even at the same commit |
| Session restarts, compacts or changes provider | Keep the same resources. No provider-specific hook is needed for provisioning |
| Manual or automatic settlement | Put `stopOnSettle` on thread-owned dev actions. Preserve shared servers, database and environment. Never rely on a settlement count |
| Reopen or snooze | The checkout can still exist. Recheck readiness on the next project action. No fresh create hook is guaranteed |
| Archive, deletion, merge, worktree removal or lost event | T3 controls cleanup. Mark missing allocations for review. Retain data until ownership and inactivity can be established |
| Restricted agent or peer launch | Setup may be skipped. Use an owner-prepared checkout or fail visibly. Never escalate access or silently use a default database |
| Handoff or disconnected client | The source keeps its resources. Prepare an independent target. A disconnected client says nothing about host idleness |

The [project action reference](https://github.com/pingdotgg/t3code/blob/v0.1.16/docs/user/t3-json.md) documents script inheritance and permission limits. T3 [chooses the first matching script](https://github.com/pingdotgg/t3code/blob/v0.1.16/packages/shared/src/projectScripts.ts#L31-L61) and supplies project root and optional worktree path. Thread settlement can be [reversed](https://github.com/pingdotgg/t3code/blob/v0.1.16/docs/user/thread-sidebar.md#settle-snooze-and-archive). [Shared children can skip cleanup](https://github.com/pingdotgg/t3code/blob/v0.1.16/apps/server/src/orchestration-v2/ThreadSettlementService.ts#L799-L820). T3 has no general project action here for every turn or standard worktree deletion. Do not take over custom layouts just to add a delete hook.

## 3. State and failure recovery

Reserve a unique allocation and port offset under a short host file lock before provisioning. Serialize mutations of one checkout. Keep unrelated checkouts independent. Persist progress after each plugin. Publish the environment only after successful setup. On retry, verify ownership, configuration and service readiness. Preserve partial state and the port reservation if a step fails. A port offset distinguishes allocations, it cannot exclude unrelated listeners.

Postgres is the first integration to prove. Scope the service to compatible project settings, isolate data by checkout, and use immutable migration-specific templates. Verify a database marker and let Postgres refuse deletion with active clients. Never derive permission to drop a database from a branch name. Explicit destruction requires a trusted checkout and a user who has stopped its consumers. Future garbage collection also requires a missing generation, grace period, no remaining users and a verified resource identity. Unknown means retain. Legacy allocations need manual review.

Share a cache only if the application actually uses its namespace. Isolate incompatible versions and projects. Avoid automatic deletion of services or volumes owned outside gov. A generated env file has no effect until an app consumes it. Never log it or include it in a benchmark.

## 4. Code boundaries

1. **HarnessAdapter** supplies optional provider hooks and T3 action examples. Resource management must work without command classification or broader permissions.
2. **OSAdapter** isolates platform metrics and process controls. Default diagnostics stay read-only.
3. **StackPlugin** checks a shared service, provisions checkout resources, returns environment values and supports hibernation and explicit teardown. The CLI owns the allocation journal.
4. **HostProvider** belongs exclusively to experimental cloud tooling. A running VM alone cannot prove readiness.
5. **WorkQueue and IdentityBroker** are prototypes outside the T3 deployment path. No distributed queue is necessary for native delegation.

Keep cloud dependencies out of gov. The optional local daemon uses NDJSON on a user-only Unix socket. Once a lease is requested, require a valid grant before starting work. The OS schedules processes. Use [T3 workflow concurrency and step pools](https://github.com/pingdotgg/t3code/blob/v0.1.16/docs/user/workflows.md#concurrency-limits) for structured fan-out and native test runner limits for subprocesses. Use host admission only where measurements justify it.

[Local history](history.md) is an optional daily summary independent of resource ownership and admission. A failed history write must not change a command result. The daemon reuses pressure observations. No additional process scans or network service are required.

## 5. Cloud progression

Start with one durable T3 environment. Persist identity, repositories, worktrees, service data and gov state. Supervise startup after mounts. Verify a real provider turn and private connectivity before reporting ready. Drain, resize and reconnect to the same environment. Measure cold boot separately from warm start.

A paired client uses authenticated HTTP and WebSockets over a reachable private route. A source environment links directly to a target using OAuth on the target's MCP endpoint. T3 handles thread creation, read-only relay, permissions and explicit handoff. See [remote access](https://github.com/pingdotgg/t3code/blob/v0.1.16/docs/user/remote-access.md) and [peer links](https://github.com/pingdotgg/t3code/blob/v0.1.16/docs/internals/05_remote.md#peer-links).

Each additional host owns independent data services. Exchange code through Git. After an ambiguous launch, reconcile the existing T3 thread before retrying. Start stopped hosts explicitly. Never infer idle time from launch age, lost connectivity or an empty queue. No throughput or fleet size is guaranteed. Measure provider quotas, storage, review capacity and cost alongside host pressure before considering automated placement.
