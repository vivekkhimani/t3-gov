# Worktrees and coding agents

## Start with one repository

Run `gov init --dry-run` at the repository root to inspect the detected services and command classes. Run `gov init` to write `gov.toml`. Review the file before provisioning anything. Use `gov init --t3` for a new project that also needs a T3 lifecycle file. For an existing `t3.json`, merge the snippet from `gov install --harness t3` by hand.

## Share a development database

Use a disposable local Postgres instance and have `psql` on PATH. Start from the [Go example](../examples/go-service/gov.toml). Adjust the host, port, user, migration directory and command for your project. The database role needs permission to create databases. Use a dedicated template name. A migration change can cause the plugin to drop and rebuild that template.

Only run plugins from a trusted checkout. Migration commands and external plugins run as your user. Add `.env.gov` to your project's Git ignore rules before continuing.

```sh
gov wt up
gov wt list
gov wt env
```

Run these commands inside an existing worktree. The first provisions configured resources and writes `.env.gov`. Load it with your application's environment loader. Treat both the file and the output of `gov wt env` as private.

Try a second worktree with a distinct name. Check that the database names differ before writing data. For multiple services, see the [multi-service example](../examples/fullstack-monorepo/gov.toml). Use separate database and environment prefixes for secondary instances.

When finished, stop your app and run `gov wt down` from the matching worktree **before** removing it. Teardown can drop the worktree database. Save anything you want to keep first.

## Connect one agent

Start the daemon from your project and check `gov status`. To try a background process without installing a user service, use `gov daemon start --install-service=false`. Stop it with `gov daemon stop` after active runs finish.

```sh
gov install --harness claude --dry-run
```

Back up the settings file shown in the preview. Remove `--dry-run` to apply the change. Start a fresh agent session, run a matching test command, and check `gov status` in another terminal. To undo the integration, remove the gov entry or restore your backup.

Claude Code and Antigravity use hooks. Codex gets permission rules, which do not automatically wrap every command. Use `gov run` explicitly when needed. Cursor shims require the generated shim directory on PATH. T3 worktree scripts handle provisioning separately from command scheduling.
