# Cloud Host Validation Checklist (Slice 10)

Before scaling to a multi-worker fleet (Slice 12), validate these three live host
invariants on the Phase 1 vertical `m8g.4xlarge` / `r8g.4xlarge` EC2 instance.

## Prerequisite (Day 1 Human Action)

1. Provision a dedicated non-prod AWS account (`dev-agents` under `Workloads > NonProd`)
   with zero cross-account access to staging/production Terraform roles or customer data.
2. Submit an **Amazon Bedrock Claude quota increase** (new AWS accounts start at `0` RPM/TPM).
3. Store an ephemeral, reusable Tailscale OAuth/auth key in SSM Parameter Store (`SecureString`)
   scoped to `tag:t3-worker` with ACLs permitting only `laptop` and `tag:t3-hub -> tag:t3-worker`.

## Validation Matrix

### 1. Exact Environment Variables Passed by T3 Code to `t3.json` Worktree Hooks
- Create a worktree thread on the cloud host with a `t3.json` `runOnWorktreeCreate` hook running `env | sort > /tmp/t3-wt-env.txt && gov wt up`.
- Confirm the exact working directory, worktree path, branch, and thread env vars T3 Code injects.
- Record findings in `examples/fullstack-monorepo/t3.json` and `cmd/gov/wt.go`.

### 2. Amazon Bedrock Configuration in T3 Code's Claude Provider
- Verify IMDSv2 (`curl -s http://169.254.169.254/latest/meta-data/` fails without a token, confirming `http_tokens=required`).
- Verify containers **cannot** reach IMDSv2 (`docker run --rm curlimages/curl ...` fails due to `http_put_response_hop_limit=1`).
- Run a Claude Code turn via `CLAUDE_CODE_USE_BEDROCK=1` on the worker host and verify zero static `ANTHROPIC_API_KEY` exists in `env`.

### 3. Unattended `t3 environment link` Pairing & `preview_*` Loopback Tunnel
- Confirm `t3 serve --tailscale-serve` exposes the worker over Tailscale HTTPS (`https://t3gov-worker-01.<tailnet>.ts.net`).
- Pair the worker 1-hop to your laptop T3 Desktop (or `t3-hub`) and verify:
  - `t3_environment_read` returns live `machine.pressure.{memory,cpu,io,disk}`.
  - `gov status` and `gov doctor` report XFS `reflink=1` disk and Linux PSI pressure.
  - A sample dev server on the worker is reachable via `preview_*` SOCKS5 loopback tunnel from your MacBook.
