# OTel GenAI FinOps & Runaway Circuit Breakers (`deploy/aws/otel`)

Each cloud worker runs a pinned OpenTelemetry Collector (`otel/opentelemetry-collector-contrib:0.163.1`) bound strictly to `127.0.0.1:{4317,4318}`.

## Telemetry Sources

| Source | Configuration | Key Attributes |
| :--- | :--- | :--- |
| **T3 Code** | `T3CODE_OTLP_{TRACES,METRICS,LOGS}_URL=http://127.0.0.1:4318/v1/...` | `environment.id`, `thread.id`, `git.branch`, `worktree` |
| **Claude Code** | `CLAUDE_CODE_ENABLE_TELEMETRY=1`, `OTEL_EXPORTER_OTLP_ENDPOINT=http://127.0.0.1:4318` | `gen_ai.usage.input_tokens`, `gen_ai.usage.output_tokens`, `gen_ai.cost.usd` |
| **Codex CLI** | `[otel]` exporter pointed at `http://127.0.0.1:4318` | `gen_ai.request.model`, tool call latency |
| **Host Node** | `hostmetrics` receiver (30s interval) | CPU, RAM, disk I/O, network |

## Runaway Circuit-Breaker Alarms (CloudWatch `T3Gov/CloudFleet`)

Configure these three CloudWatch alarms on `/t3-gov/fleet/metrics` wired to an SNS topic or Lambda kill-switch that interrupts stuck threads or stops the worker:

1. **Stuck Reasoning Loop:** `inference_calls / max(tool_calls, 1) > 15` sustained for 5 minutes on a single `thread.id`.
2. **Per-Thread USD Ceiling:** `sum(gen_ai.cost.usd)` grouped by `thread.id` exceeds `$15.00` (configurable per team).
3. **CI Retry Cap:** Enforce max 2 automated CI retry rounds per PR branch in workflow/orchestrator metadata.

## True Total Cost per Merged PR

In Langfuse v3 or Grafana, join on `git.branch`:

```text
Total Cost per Merged PR = SUM(gen_ai.cost.usd by git.branch) + (EC2_hourly_rate * active_worktree_hours_share)
```

## Quick Start on a Worker Host

```bash
docker run -d --name t3gov-otel \
  --restart unless-stopped \
  --network host \
  -e AWS_REGION=us-east-1 \
  -e HOSTNAME="$(hostname)" \
  -e T3GOV_FINOPS_OTLP_ENDPOINT="https://cloud.langfuse.com/api/public/otel" \
  -e T3GOV_FINOPS_OTLP_TOKEN="<token-from-ssm>" \
  -v "$(pwd)/collector-config.yaml:/etc/otelcol-contrib/config.yaml:ro" \
  -v /var/lib/otelcol:/var/lib/otelcol \
  otel/opentelemetry-collector-contrib:0.163.1
```
