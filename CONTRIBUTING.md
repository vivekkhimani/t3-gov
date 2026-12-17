# Contributing to t3-gov

For a bug, start with the smallest command that reproduces it. For a feature, describe the workflow you want to improve in the [issue chooser](https://github.com/vivekkhimani/t3-gov/issues/new/choose). Send security reports [privately](SECURITY.md).

## Run a local build

Use Go 1.24 or newer, Git and Make on macOS or Linux. Fork the repository, clone your fork, and run these from the checkout.

```sh
make build
./bin/gov version
./bin/gov top --once
go test ./...
```

Use `./bin/gov` to test your changes without replacing an installed copy. For scheduler changes, use a temporary socket so your test daemon stays separate from your normal one.

```sh
tmp=$(mktemp -d)
./bin/gov daemon run --socket "$tmp/test.sock" --pid "$tmp/test.pid" &
daemon_pid=$!
for i in 1 2 3 4 5; do
  [ -S "$tmp/test.sock" ] && break
  sleep 1
done
./bin/gov run --socket "$tmp/test.sock" -- echo hello
./bin/gov status --socket "$tmp/test.sock"
./bin/gov daemon stop --socket "$tmp/test.sock"
wait "$daemon_pid"
```

## Find the code

| Change | Start here |
| --- | --- |
| Commands, flags and output | [cmd/gov](cmd/gov/) and [internal/tui](internal/tui/) |
| Process attribution and platform support | [telemetry](internal/telemetry/) and [osadapter](internal/osadapter/) |
| Scheduling, IPC and process cleanup | [core](internal/core/) |
| Agent integrations and command classification | [harness](internal/harness/) and [config](internal/config/) |
| Worktree provisioning | [plugin registry](internal/plugins/registry.go) and [examples](examples/) |
| Experimental cloud workers | [cmd/fleetd](cmd/fleetd/) and [internal/fleet](internal/fleet/) |

Read the [architecture](docs/architecture.md) for design constraints and the [plan](docs/plan.md) for implementation history. Keep cloud dependencies out of `cmd/gov`. Keep default diagnostics read-only. Pre-tool hooks have a 10 ms budget, so defer waiting to `gov run`. On macOS use `nice` for background slots and avoid `taskpolicy -b`.

## Add a stack integration

Start with an executable in a trusted project.

```toml
[plugins.my-mysql]
exec = "./scripts/gov-mysql-plugin"
host = "127.0.0.1"
port = 3306
```

Read one JSON object from stdin per invocation. It contains `verb`, `config` and, except for `ensure_shared`, a `worktree`. Handle `ensure_shared`, `provision`, `env`, `hibernate` and `teardown`. Send diagnostics to stderr and a single response to stdout. For example, a successful provision can return

```json
{"ok":true,"env":{"DATABASE_URL":"mysql://127.0.0.1:3306/wt_auth"}}
```

For a built-in, implement [StackPlugin](internal/plugins/registry.go) and register the constructor in `NewDefaultRegistry`. Test repeated setup and teardown with two worktrees. Add example configuration under `examples/<stack>/` and run `go test ./internal/config -run TestAllExamplesValidate`.

## Before opening a pull request

Keep the change focused. Add a regression test for a bug and update affected examples. Run the relevant checks with golangci-lint v2 installed.

```sh
make vet
make test-race
make lint
make cross-build
```

Include what you ran, the platform, and any checks you skipped. For CLI changes, include a short before-and-after example with private names and paths removed.
