# Security Policy

## Trust Boundaries

- **Local daemon (`govd`):** Listens exclusively on a user-owned Unix domain socket (`~/.local/run/govd.sock`, mode `0600`, inside a `0700` directory). Never binds a public TCP port.
- **Plane separation:** `cmd/gov` compiles with zero cloud SDKs or credential providers.
- **Checkout trust.** Use trusted projects and dedicated development services. Plugins and migrations run with your user privileges. Database names and ownership markers protect against mistakes within a trust boundary. They are not a sandbox.
- **Private data.** Raw doctor reports, worktree state, command arguments and generated environment files may contain sensitive information. [Daily history](docs/history.md) collects aggregate counters only when enabled.
- **Cloud.** The fleet prototype is disabled in source. Do not connect v0.1.0 to real queues or use it to stop workers.

## Reporting a Vulnerability

Please [report suspected security issues privately](https://github.com/vivekkhimani/t3-gov/security/advisories/new). Remove real credentials and personal data from reproductions. We aim to acknowledge reports within 48 hours.
