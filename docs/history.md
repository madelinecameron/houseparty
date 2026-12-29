# Investigate a deployment

Run `houseparty history acme prod web --local` to see the latest
deployments recorded on this machine. Then narrow the time window
or inspect a specific deployment.

```sh
houseparty history acme prod web --local --since 7d
houseparty history acme prod web --local --failed
houseparty history acme prod web --local --json -n 5
```

A dry run adds no record. Real deployments append to
`~/.houseparty/deploys.jsonl` by default. The history is local to the machine that ran the deployment.
A teammate's deployment on a different machine will have its own log.

## Read a record

`history --json` returns the most recent records first and folds a watch
result into the corresponding deployment. Check the watch and rollback
fields even if the initial command succeeded.

| Field | What it tells you |
| --- | --- |
| `id` and `time` | Which attempt started when, in UTC |
| `project`, `env` and `service` | What it targeted |
| `ok` | Whether the deploy itself succeeded |
| `health_check` | Whether a health check was configured |
| `revision` | Running revision if Houseparty could read it after success |
| `previous_revision` | Previous successful revision that survived rollback, when known |
| `commits` | New commits from a GitHub comparison when the revisions are available |
| `watch` | Result of a follow-up watch |
| `rolled_back`, `rolled_back_to` and `rolled_back_at` | Whether and when a prior commit or image was restored |

Configure [revision discovery](inventory.md#compare-a-deployed-revision-with-git)
to populate source information. See the [record definition](../internal/history/history.go)
for the complete schema.

## Trace one incident

Take the ID from history and use it in the following command.

```text
houseparty history acme prod web --recovery <deploy-id>
```

The timeline combines adjacent attempts, the watch and rollback, and
available issue or pull request links. Pass `--operator <file>` to include
an Operator execution report. Use `--json` for automation. Missing evidence
is marked unavailable.

A rollback can restore service while the underlying problem remains.
A deployment-time rollback alone leaves recovery uncertain because the
record cannot confirm subsequent health. Look for a successful rollback
watch or verified recovery action, then a later linked fix whose watch
passed. See [timeline logic](../internal/history/recovery.go).

Use `--work-ref <ref>` with `deploy --watch` to attach work links, and
`--pr-url` for the pull request. These references stay in the local log.

## Metrics

Houseparty can send deployment metrics to VictoriaMetrics using
`HOUSEPARTY_METRICS_URL` or the scheme and host from the registered
`metrics` service's `health.http`. The timestamp and duration series
receive a sample per deployment. Count samples to measure frequency.

```promql
sum by (project, env, service) (count_over_time(houseparty_deploy_timestamp_seconds[7d]))
```

When GitHub revision data is available through `gh`, Houseparty can
report the number of commits ahead of a deployment. It can also measure
the time from pull request merge to deployment when there is a previous
revision to compare. For median lead time over 30 days, use the histogram.

```promql
histogram_quantile(0.5, sum by (le) (sum_over_time(houseparty_pr_merge_to_deploy_seconds_bucket[30d])))
```

[Deployments](deployments.md) · [Guarded recovery](recovery.md) · [Commands](commands.md)
