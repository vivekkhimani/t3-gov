# T3 workflow review

18 December 2026 · t3-gov v0.1.0 (d19f366) · T3 Code v0.1.16 · Decision proposal

**Changes needed.** Keep a T3 host responsive while several agents work in separate or shared checkouts. Let someone add a larger host or a second host without learning another way to run agents. The current release is useful for diagnosis. Keep automated database teardown, fleet execution and automatic host shutdown out of real workloads until the failure cases below pass.

## Where responsibility belongs

| Owner | Responsibility | Signal to use |
| --- | --- | --- |
| T3 Code | Threads, agents, worktree creation and cleanup, remote access, permissions, delegation and handoff | Native project scripts, environment identity and linked environments |
| Project | Which services may be shared, test parallelism, commands that start expensive work | A reviewed project configuration and normal project tasks |
| gov on one host | Track owned resources, reserve ports, check readiness, report pressure and limit starts of known expensive tasks | Local state, observed host headroom and explicit task starts |
| Cloud provisioning | Create, resize, start and stop a durable T3 environment | Provider lifecycle plus verified T3 readiness |

A thread is useful for attribution. An idle thread does not need a test slot. A worktree can outlive a thread, and one test command can create dozens of workers. Make resource lifetime follow actual use. Keep one local authority for shared allocations. Avoid a second thread database, mandatory per-command hooks or a cross-host process scheduler.

## Findings in the released code

### 1. Worktree isolation comes first

- **Reproduced.** Two concurrent `gov wt up` processes with temporary roots `feature-a` and `feature_a`, an isolated HOME and a delayed no-op plugin both wrote `GOV_PORT_BLOCK=0` and `GOV_WORKTREE_SLUG=feature_a`. One state rename failed. [Allocation](../internal/plugins/state.go#L65-L107) checks free slots before [provisioning](../cmd/gov/wt.go#L73-L159) and saves later. The [slug](../internal/plugins/registry.go#L315-L329) loses punctuation. Reserve a stable project and worktree ID plus a unique block under a short cross-process lock before external calls. Make simultaneous requests for the same root join the same operation.
- **Data loss risk, reviewed only.** [Down](../cmd/gov/wt.go#L182-L212) reconstructs resources from current configuration, discards state after cleanup errors and can invoke a [forced database drop](../internal/plugins/pg_template.go#L236-L243). Record exact resource names and service identity after each successful step. Never adopt an existing database by name alone. Releasing a thread must preserve shared or uncertain allocations. Require verified ownership and no remaining users for deletion. Keep failures visible and retryable. Start with explicit cleanup.
- [Compose](../internal/plugins/compose_shared.go#L36-L52) defaults unrelated projects to the same name. Share only compatible services within one project and host. Use a stable Compose source, verify readiness and isolate mutable data. A cache prefix requires an application that honors it. Skip sharing where isolation is unknown.
- [Generated setup](../internal/config/init.go#L310-L335) omits `async: false`. T3 [defaults to asynchronous setup](https://github.com/pingdotgg/t3code/blob/v0.1.16/apps/server/src/project/ProjectSetupScriptRunner.ts#L710) and [selects the first matching script](https://github.com/pingdotgg/t3code/blob/v0.1.16/packages/shared/src/projectScripts.ts#L31-L61). Compose with existing setup and settlement scripts. Wait for required resources, surface failures, and make the app task explicitly load `.env.gov`. Verify the application's actual database and port before declaring success. T3 [protects shared checkouts during cleanup](https://github.com/pingdotgg/t3code/blob/v0.1.16/docs/user/project-settings.md#worktree-settings). Thread settlement alone cannot prove that a database is disposable.

### 2. Keep the host responsive

- **Reproduced.** With a private socket, one `docker-build` slot occupied by a three-second sleep, and two queued echo commands, killing only the test daemon caused both waiters to start and exit zero. [The client falls through to execution on EOF or error](../cmd/gov/run.go#L75-L107). Once submitted, require a valid grant or return a visible retryable failure. Keep any explicit offline mode distinct from losing an existing queue.
- [Admission and slot assignment](../internal/core/scheduler.go#L414-L455) allow the first job over the RAM budget unless pressure is critical. The [watchdog](../internal/core/watchdog.go#L35-L51) excludes the first job of each class. A build, browser and test can all be exempt. Pausing a process leaves its memory allocated. Prefer a host-wide reserve for T3 and the OS, lower native test/build worker counts first, defer expensive starts when capacity is uncertain, and offer bounded waits with cancellation. Use OS/container limits for owned cloud workloads. An admission check alone cannot contain arbitrary processes.
- [The wrapper](../cmd/gov/run.go#L62-L74) omits the environment hash used by [deduplication](../internal/core/scheduler.go#L167-L176). Two clean checkouts at the same revision in identically named subdirectories can have different databases. Disable result sharing by default. Keep matching shell text optional. [Claude rewrites](../internal/harness/claude.go#L14-L28) also emit an allow decision, and [Codex installation](../internal/harness/codex.go#L9-L24) adds prefix permissions. Separate authorization from resource policy. Never require broader agent access for scheduling.
- Compare the same mixed workload with and without gov. Measure interactive T3 latency, pressure duration, swap growth, peak aggregate worker memory, queue delay, completion time, service count and leftovers. Start with the real project's heaviest test, browser and build tasks. If runner limits and shared services suffice, omit the daemon for that project. Defer MCP multiplexing, generic command rewriting, pause/resume and learned scheduling until a measured gap justifies each.

### 3. One reliable remote environment before a fleet

- [Packer](../deploy/aws/packer/t3-worker.pkr.hcl#L88-L114) does not provision the full runtime. [Boot](../deploy/aws/terraform/user_data.sh.tftpl#L8-L37) assumes AWS CLI, conditionally skips missing binaries and starts T3 unsupervised. Install pinned prerequisites, supervise services, persist T3 identity, repository and data, and return a verified endpoint and native pairing instructions. Test provider access and a real turn after reboot.
- **Do not use the worker with a real queue.** [The executor](../cmd/fleetd/main.go#L215-L218) reports success after printing a task. [The controller](../internal/fleet/controller.go#L290-L305) can complete that lease. Remove real claims until an actual T3 result can be verified. [EC2 discovery](../internal/fleet/hostprovider/aws/ec2.go#L136-L145) uses launch time as activity and leaves active slots unset. [Scale-down](../internal/fleet/controller.go#L124-L139) can stop a busy host. [Scheduled stop](../deploy/aws/terraform/variables.tf#L60-L69) defaults on. Default both off. Unknown activity must prevent automatic shutdown.

## Connection and scaling contract

1. **Provision once.** A host template accepts compute size, persistent storage, private reachability and project selection. Report ready only after a T3 health check, verified environment identity, usable provider and project readiness. Keep pairing secrets out of persistent outputs.
2. **Client to host.** Use T3's [native pairing and remote access](https://github.com/pingdotgg/t3code/blob/v0.1.16/docs/user/remote-access.md) over a private HTTPS route such as Tailscale Serve. T3 handles authenticated HTTP and WebSocket RPC and events. Pairing a client and linking two servers are different operations. No public gov socket.
3. **Vertical.** Drain active work, preserve data and T3 identity, resize the host, restart and verify the client sees the same environment and threads. Re-evaluate capacity on startup. This may require downtime.
4. **Horizontal.** Add independent T3 environments with their own checkouts and service pools. A client can pair with each directly. For [delegation](https://github.com/pingdotgg/t3code/blob/v0.1.16/docs/user/subagents.md), link the source to the target through T3. [Peer links](https://github.com/pingdotgg/t3code/blob/v0.1.16/docs/internals/05_remote.md#peer-links) use OAuth at the target's `/mcp` endpoint and relay read-only thread streams. Use normal Git branches and PRs for integration. Choose a destination for new work explicitly. Existing threads remain on the original environment unless deliberately handed off.
5. **Respect restricted links.** [Below Full access](https://github.com/pingdotgg/t3code/blob/v0.1.16/docs/user/remote-access.md#link-another-environment), linked work skips project setup scripts. Prepare approved dependencies on the host ahead of time or report the missing prerequisite and require setup by its owner. Never silently fall back to a shared default database or elevate access. Verify the restricted path separately.
6. **No new host-to-host protocol initially.** Local `gov run` uses newline-delimited JSON over the host's Unix socket. The prototype hub and worker poll DynamoDB when configured, otherwise each uses private in-process memory. Neither transports T3 threads. Add automatic placement only if manual host choice proves costly. A future placement service would need fresh capacity, draining state, stable request IDs and reconciliation with T3 on ambiguous launches.

## Acceptance order

1. Two projects, simultaneous worktree creation, two agents sharing a checkout, conflicting names, changed configuration, failed provisioning and cleanup retries. Verify application-level isolation and zero cross-deletion.
2. Run identical mixed workloads on a constrained host. Verify unrelated commands remain responsive, no queued job starts after daemon loss, cancelling a task cleans up only its children, and measured host pressure improves.
3. Provision one remote environment, pair a client, run a real provider task, restart, resize and reconnect. Confirm the same thread and data survive.
4. Add a second host and delegate a task using a restricted link. Verify setup behavior, result visibility, disconnect recovery, no duplicate work and no shutdown with active or unknown activity.

Three independent implementation reviews plus direct checks of the installed T3 version and upstream source. Local race tests, vet, lint and eight cross-builds passed. The two reproductions used temporary state and harmless commands. No production databases, running user services or cloud infrastructure were changed. Remote lifecycle and mixed-load targets remain unverified.
