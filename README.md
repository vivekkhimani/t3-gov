# t3-gov

**Give each T3 Code worktree its own database without starting another Postgres server.**

When two agents work on different branches, they can run migrations and tests against separate copies of the same template. Agents sharing a checkout keep the same data across turns. T3 handles threads, terminals and remote connections.

[Get started](#try-it-locally) · [Worktree setup](docs/worktrees.md) · [Benchmarks](docs/benchmarks.md) · [Roadmap](docs/plan.md)

> **Development preview.** The checkout safeguards and `gov wt exec` below require a source build. If you installed v0.1.0, remove automatic `gov wt down` settlement actions before using shared data. The old command can force-drop databases. [Upgrade notes](docs/worktrees.md#upgrading-from-v010)

## Try it locally

From a checkout of this repository on macOS or Linux with Go 1.24+ and Make, run a read-only diagnostic.

```sh
make build
./bin/gov doctor
./bin/gov top --once
```

Look for duplicated services and memory-heavy worktrees. Neither command needs a daemon, agent hooks or cloud account.

### Two worktrees, one Postgres server

Run a disposable comparison with Docker, Git and Python 3.9+. It creates two temporary Git worktrees, writes a different value in each database and checks both results. It publishes no ports and removes its test containers on exit.

```sh
docker pull postgres:17-alpine
./scripts/bench-postgres.py
```

On one 16 GiB Mac running OrbStack, the two worktrees used **46% less Postgres container memory at readiness** with a shared server. Both configurations passed all isolation checks.

| Median of five runs | Separate servers | Shared server |
| --- | ---: | ---: |
| Postgres containers | 2 | 1 |
| Databases for the worktrees | 2 | 2 |
| Container memory at readiness | 62.09 MiB | 33.76 MiB |
| Time to both successful readbacks | 4.04 s | 3.78 s |

These are small, fresh databases. [See every run and the limitations](docs/benchmarks.md#first-local-trial) before estimating savings on your machine.

## Connect a trusted T3 project

Run `make install` here and put `~/.local/bin` on the T3 server's PATH. In your application repository, preview the settings with `gov init --dry-run`. For a new setup, `gov init --t3` writes project configuration and a T3 creation action. Review both files before running them. If you already have T3 actions, [merge setup into the existing action](docs/worktrees.md).

| When | What happens |
| --- | --- |
| T3 creates an eligible worktree | The setup action runs `gov wt up` before the agent starts. |
| Your app needs the database | Use `gov wt exec -- npm test` or wrap your usual project command. |
| A turn ends or a thread settles | Keep checkout data for other agents and later turns. T3 can stop thread-owned dev terminals. |
| You finish with the checkout | Check `gov wt list`, stop consumers and explicitly release disposable resources before removing the checkout. |

Start with [the Postgres guide](docs/worktrees.md). [Other stack examples](examples/) are starting points that need project-specific validation. [Optional command limits](docs/worktrees.md#optional-command-limits) work independently of checkout setup.

## Compare your own runs

Run `gov history enable` to keep 30 days of local counters. Compare complete weeks with `gov history --days 7 --offset 1` and `gov history --days 7 --offset 8`. [Local history](docs/history.md) covers setup, command failures, queue time and optional daemon pressure samples. Collection is off by default.

## Project links

[Install](docs/install.md) · [Contribute](CONTRIBUTING.md) · [Architecture](docs/architecture.md) · [Report a bug or request a feature](https://github.com/vivekkhimani/t3-gov/issues/new/choose) · [Security](SECURITY.md) · [MIT license](LICENSE)
