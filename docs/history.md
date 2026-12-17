# Local history

Use `gov history` to see whether your recorded work is waiting longer or failing more often. History is off until you enable it. The CLI never uploads these measurements.

```sh
gov history enable
gov history
gov history --days 7 --offset 1
gov history --days 7 --offset 8
gov history --days 30 --json > gov-history.json
```

The default covers seven UTC dates including today. Offsets 1 and 8 compare the last seven **complete** days with the preceding seven. An empty date means there are no observations. Compare sample counts before interpreting percentages. The JSON contains the covered dates, daily records and totals. Put exports outside the repository if you don't intend to share them.

## What a row means

| Field | Meaning |
| --- | --- |
| Setups, setup failures, mean setup | Calls to `gov wt up`, including repeat checks and failed attempts. Duration includes setup and waiting for the checkout lock |
| Commands and failures | Completed invocations of `gov run` and launched `gov wt exec` commands. A failed grant counts as a failed run. Nested wrappers count separately |
| Queued and wait | Runs that received a queue notice, and total time from the first notice until grant or failure. Command time already includes waiting |
| Warning and critical samples | Samples in those pressure states divided by successful host samples. The current daemon samples on its first successful poll and about once a minute thereafter |
| Peak swap | Highest sampled host swap usage during the period in MiB. It can include pressure from other applications |

Commands are attributed to their completion date. Counts are best effort. A killed process might never record completion. Commands that bypass gov, agent turns, reviews and merged changes are outside this data. Command time can overlap. It cannot be summed into developer hours saved. Without a current running daemon there are no pressure readings. Setup and command counters work without one.

## Storage and controls

```sh
gov history disable
gov history clear
```

Disable keeps existing records. Clear drops the records and preserves the enabled setting. Disable first to stop recording. The CLI displays the path to the private state file, normally `~/.local/state/gov/history.json`. An absolute `XDG_STATE_HOME` replaces `~/.local/state`. Use the same location for the daemon and CLI. Each OS user and host gets its own history.

The file holds up to 30 UTC days of counters and maxima. Old days age out of queries and are pruned on the next write. Writers lock a sibling file and atomically replace the JSON with mode 0600. No project, path, command, output, token, branch or agent identifiers are stored in these counters. Activity dates and counts can still be sensitive. Clearing history leaves worktree state and the scheduler's separate estimates in `stats.json` alone. Those estimates cannot reconstruct earlier days. There is no retroactive data collection.

## Why this design

The [XDG state convention](https://specifications.freedesktop.org/basedir/latest/) locates persistent history outside a checkout. [Go telemetry](https://go.dev/doc/telemetry) separates local collection from uploading. [Docker Buildx](https://docs.docker.com/reference/cli/docker/buildx/history/) gives history its own CLI command. Here the bounded daily table fits in one file. A database would become worthwhile for indexed per-run queries or long retention.

For longer local studies, save dated JSON reports and replace overlapping days when combining them. Never add the totals of overlapping windows. See the [benchmark protocol](benchmarks.md) for controlled comparisons.

## Future cloud export

Keep the same definitions on each T3 host. If needed, send counters, duration histograms and sampled gauges through an opt-in [OpenTelemetry Collector](https://opentelemetry.io/docs/concepts/signals/metrics/) to a time-series backend such as CloudWatch. Use bounded labels such as operation, result and host size. Keep host, repository, prompt and task identifiers out of public exports. A collector's retry queue is not a queryable archive. Daily means cannot recover p95, so record histograms at the source before making latency claims. No gov history exporter or cloud backend is enabled by this change.
