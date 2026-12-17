# Contributing to `t3-gov`

Thank you for contributing to `t3-gov`! Before opening a pull request, read **[CLAUDE.md](CLAUDE.md)** and **[docs/architecture.md](docs/architecture.md)**.

## Core Engineering Invariants

1. **Strict Plane Separation:** `cmd/gov` MUST compile with **zero** cloud SDK, Terraform, or `internal/fleet` imports (enforced by `TestZeroCloudSDKImports`). Plane 3 cloud code lives exclusively under `internal/fleet/` and `cmd/fleetd/`.
2. **Never use `taskpolicy -b` on macOS:** Background throttling uses `nice 10` (`setpriority`) and `SIGSTOP`/`SIGCONT` under critical memory pressure.
3. **`gov hook pre-tool` stays `<10ms`:** Never dial `govd.sock`, spawn subprocesses, or sleep inside `gov hook`.
4. **Stdlib-first Go:** Keep `go.mod` minimal. Avoid pulling heavy transitive dependencies unless strictly justified.

## Local Verification Gates

Run all four checks before opening a PR (CI runs the exact same checks on Ubuntu and macOS):

```bash
go vet ./...
go test -race -count=1 ./...
golangci-lint run ./...
GOOS=linux golangci-lint run ./...
```

---

## Writing a Custom 5-Verb `StackPlugin` (Contract 3)

You can add support for any database, cache, or dependency tree in **two ways**:

### Option A: External `exec:` Plugin (Any Language, Zero Go Changes)

Point a plugin block in `gov.toml` at any executable that reads a JSON request on stdin and writes a JSON response on stdout:

```toml
[plugins.my-mysql]
exec = "./scripts/gov-mysql-plugin"
host = "127.0.0.1"
port = 3306
```

Your executable receives one JSON object on stdin:

```json
{
  "verb": "ensure_shared | provision | env | hibernate | teardown",
  "worktree": { "slug": "wt-auth", "path": "/path/to/wt", "branch": "feat/auth" },
  "config": { "host": "127.0.0.1", "port": 3306 }
}
```

And prints JSON on stdout:

```json
{
  "env": { "DATABASE_URL": "mysql://127.0.0.1:3306/wt_auth" },
  "ports": { "mysql": 3306 }
}
```

### Option B: Built-In Go Plugin (`internal/plugins/`)

Implement the 5-verb `StackPlugin` interface in `internal/plugins/` and register it in `NewDefaultRegistry()`:

```go
type StackPlugin interface {
    Name() string
    EnsureShared(ctx context.Context, cfg PluginConfig) error
    Provision(ctx context.Context, wt WorktreeRef) (ProvisionResult, error)
    Env(ctx context.Context, wt WorktreeRef) (map[string]string, error)
    Hibernate(ctx context.Context, wt WorktreeRef) error
    Teardown(ctx context.Context, wt WorktreeRef) error
}
```

---

## Writing a Custom `HostProvider` (~150 LOC, Plane 3)

To run `fleetd` on **Hetzner Cloud, GCP, Fly.io, DigitalOcean, or bare-metal SSH** instead of AWS EC2, implement Contract 4's 5-verb interface under `internal/fleet/hostprovider/<provider>/`:

```go
type HostProvider interface {
    List(ctx context.Context) ([]Host, error)
    Start(ctx context.Context, hostID string) error
    Stop(ctx context.Context, hostID string) error
    Spawn(ctx context.Context, spec HostSpec) (Host, error)
    Terminate(ctx context.Context, hostID string) error
}
```

See [internal/fleet/hostprovider/aws/ec2.go](internal/fleet/hostprovider/aws/ec2.go) for a complete ~150-LOC reference implementation with mockable tests.

---

## Adding a Multi-Stack Example

Add `examples/<stack>/gov.toml` and `examples/<stack>/t3.json`. The test suite (`TestAllExamplesValidate` in `internal/config/config_test.go`) automatically loads and validates every example file on CI so examples never drift out of date.
