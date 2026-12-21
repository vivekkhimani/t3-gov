# T3 worktree setup

Use a source build from this branch. Run gov on the machine hosting the T3 project. The local user needs access to the intended development services.

## Upgrading from v0.1.0

Remove any automatic `gov wt down` action from T3 project settings and repository files **before** continuing. Older binaries can force-drop data on settlement. Upgrade the CLI on every host, verify `command -v gov` in a T3 terminal and inspect `gov wt list`. The new CLI refuses legacy allocations without ownership information. Back up existing databases and review legacy state manually. There is no automatic adoption or migration. Avoid mixing old and new binaries against one state file. The prototype fleet dispatch commands have been disabled.

## Start with a disposable Postgres service

Use an existing local development server with a role allowed to create databases. Install `psql`, or set `container` to a running Postgres container with `psql`. Configure the actual database credentials privately. Never commit passwords. Use a dedicated service for each trust boundary. Separate databases under the same role prevent accidental collisions but do not isolate untrusted users.

Add `.env.gov` to the application repository's ignore rules before provisioning. A minimal `gov.toml` for a local test instance looks like this.

```toml
version = 1

[plugins.pg-template]
host = "127.0.0.1"
port = 5432
user = "postgres"
template_db = "demo_tpl"
# Optional: map plugin outputs onto framework-specific variable names (fails visibly on typos)
env_map = { POSTGRES_HOST = "PGHOST", POSTGRES_PORT = "PGPORT", POSTGRES_DB = "PGDATABASE", POSTGRES_USER = "PGUSER" }
```

Any `[plugins.<name>]` block supports `env_map` so frameworks expecting custom names (such as `POSTGRES_DB`, `SQLALCHEMY_DATABASE_URI`, or `REDIS_HOST`) receive the isolated checkout values directly through `gov wt exec` without shell wrapper glue. If a mapped source key is not emitted by the plugin, `gov wt up` fails visibly instead of letting the app fall back to a default database.

For a pre-migrated template, set `migrations_dir` and `migrate_cmd`. The plugin fingerprints migration files and the command to choose a template. Older templates remain until reviewed. Existing checkout databases retain their data and need normal application migrations as the branch evolves. A failed migration can leave an unfinished template requiring owner inspection. Only run reviewed configuration. Migration and plugin commands execute as your user.

## Connect project actions

For a new project, preview `gov init --dry-run`, then run `gov init --t3` and review generated settings. In T3 Code v0.1.16, [import the actions](https://github.com/pingdotgg/t3code/blob/v0.1.16/docs/user/t3-json.md#project-actions-scripts) under **Settings → Projects → Actions**. Writing a file alone does not update an existing project's saved actions. Check the [effective scripts](https://github.com/pingdotgg/t3code/blob/v0.1.16/packages/shared/src/projectScripts.ts) after saving. Verify the T3 terminal can find gov, then create a new checkout and confirm its actual path appears as ready in `gov wt list`. Fold setup into the first creation script. If migrations depend on installed packages, install those first. Never replace existing actions blindly.

```json
{
  "scripts": [
    {"id":"setup","name":"Prepare checkout","icon":"configure","command":"gov wt up","runOnWorktreeCreate":true,"async":false},
    {"id":"dev","name":"Start app","icon":"play","command":"gov wt exec --setup -- npm run dev","runOnWorktreeCreate":false,"stopOnSettle":true}
  ]
}
```

Creation actions do not backfill existing checkouts. In a **trusted** checkout, `gov wt exec --setup -- npm run dev` runs setup if no allocation exists. Plugins can execute project code. Use this only where you already trust setup. Missing plugin configuration, failed setup, partial state or config drift blocks the command. Review partial setup and retry with `gov wt up`. Ready allocations are reused without a live service probe. Run your project's migrations against the isolated database before serving requests. A database clone can be empty.

T3 can skip setup on restricted agent launches. Have the owner prepare that checkout separately. `gov wt exec` requires a ready record and matching plugin settings, then starts the command with the saved variables. It does not run setup, elevate access or check live connectivity. Make app startup verify its expected database. A plain agent shell does not inherit settings from another terminal. Wrap the actual test and app entrypoints or configure their environment loader.

## Reopen and remove

Use `gov wt up` again to check provisioning after a restart. Check `gov wt list` for pending or failed operations. Keep `.env.gov`, `gov wt env` and JSON state private. Avoid sourcing generated values as shell code.

Settlement preserves the checkout. When you no longer need it, stop all consumers, save data you want and run `gov wt down --destroy` in the checkout before removing it. This can delete databases. Plain `gov wt down` retains the allocation. Active managed commands and busy Postgres connections block destruction. Retry failed cleanup after addressing the cause. Changed plugin settings or a replacement checkout require manual review. External plugins must tolerate retries. Missing worktrees are not automatically collected.

## Optional command limits

Prefer native worker limits and T3 workflow concurrency. For additional host admission, run `gov daemon run` in one terminal and `gov run --class=backend-test -- go test ./...` in another. Inspect `gov status`. Without a reachable daemon the command runs directly. A disconnect after submitting a request fails the command before execution. Explicitly configured result sharing can be incorrect for different environments. Leave it disabled.

Global harness integrations are optional. Check `gov install --harness claude --dry-run` before changing settings. Some integrations alter permission rules. No provider-specific hook is required for worktree provisioning.
