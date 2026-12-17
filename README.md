# t3-gov

When three coding agents start test suites at once, **gov** shows which worktrees are using memory and lets you queue heavy commands across them. It runs locally on macOS and Linux. You can use it from a terminal without connecting an agent or a cloud account.

[Installation](docs/install.md) · [Worktrees and agents](docs/worktrees.md) · [Examples](examples/) · [Contributing](CONTRIBUTING.md)

## See where your memory went

With Go 1.24 or later, install the CLI and run a read-only check.

```sh
go install github.com/vivekkhimani/t3-gov/cmd/gov@latest
gov doctor
gov top --once
```

[Download a prebuilt binary](https://github.com/vivekkhimani/t3-gov/releases/latest) if you don't use Go.

Start with the **BY HARNESS** table in `gov doctor`. If one agent accounts for most of the memory, run `gov top` to see its worktrees update live. Press `q` to quit. Neither command needs a daemon or changes running processes.

## Queue a test run

In a trusted project, start the scheduler in one terminal. It exits when you press Ctrl-C.

```sh
gov daemon run
```

In another terminal, wrap your usual command. For example, in a Go module run

```sh
gov run -- go test ./...
```

Run `gov status` while the tests are running to see active commands, reserved memory, and the waiting queue. If a command has to wait, its terminal shows a message like this.

```text
[gov] queued pos=1 eta=29s (ram budget exceeded (10500+1500+1500 MB > 12288 MB))
```

Only commands that go through `gov run` enter the queue. If the daemon is unreachable, the command runs directly. Check `gov status` before relying on limits.

## Try it in your project

| Goal | First step |
| --- | --- |
| Preview settings for your stack | `gov init --dry-run` |
| Run the scheduler in the background | `gov daemon start` installs a user service by default |
| Preview a Claude Code hook | `gov install --harness claude --dry-run` |
| Share Postgres across worktrees | [Configure a disposable development stack](docs/worktrees.md) |

See the [Go](examples/go-service/), [Next.js and FastAPI](examples/nextjs-fastapi/), [Rails](examples/rails-postgres/), [Rust](examples/rust-cargo/), and [multi-service](examples/fullstack-monorepo/) examples. The optional cloud worker `fleetd` is experimental.

## Help and development

[Report a bug or request a feature](https://github.com/vivekkhimani/t3-gov/issues/new/choose) · [Report a security issue privately](SECURITY.md) · [Development guide](CONTRIBUTING.md) · [Architecture](docs/architecture.md) · [MIT license](LICENSE)
