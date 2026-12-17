# Security Policy

## Trust Boundaries

- **Local daemon (`govd`):** Listens exclusively on a user-owned Unix domain socket (`~/.local/run/govd.sock`, mode `0600`, inside a `0700` directory). Never binds a public TCP port.
- **Plane separation:** `cmd/gov` compiles with zero cloud SDKs or credential providers.
- **Release 3 cloud workers (`fleetd`):** Designed around zero long-lived static secrets on worker VMs (1h repo-scoped GitHub App tokens, IMDSv2 hop-limit=1, Bedrock IAM / host credential-brokering egress proxy).

## Reporting a Vulnerability

Please [report suspected security issues privately](https://github.com/vivekkhimani/t3-gov/security/advisories/new). Remove real credentials and personal data from reproductions. We aim to acknowledge reports within 48 hours.
