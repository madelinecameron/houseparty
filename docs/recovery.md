# Recover a service

Start with the [deployment history](history.md). Check the most recent
watch result, the running revision and current service health. An older
incident report may describe a version that has already been replaced.

For a normal rollout use [deploy and watch](deployments.md#watch-a-deployment).
The three commands here are for automation that can supply an exact target,
an expected deployment or revision, and a stable action ID. The caller
remains responsible for authorization, rate limits and verification.

## Choose the action

| Situation | Command | Evidence required |
| --- | --- | --- |
| A unit failed or a running service stopped responding | `restart-service` | The expected deployment previously passed its watch |
| A deployment failed its watch and automatic rollback failed | `restore-service` | The failed deployment is still current and its healthy predecessor is recorded |
| Ship a specific service only if the running revision still matches | `deploy-service` | Full commit ID of the revision currently running |

Use full names. The syntax below uses placeholders. Replace them and
start with `--dry-run` to inspect the request without contacting the server.

```text
houseparty --json restart-service <project> <env> <service> <expected-deploy-id> <action-id> --dry-run
houseparty --json restore-service <project> <env> <service> <expected-deploy-id> <action-id> --dry-run
houseparty --json deploy-service <project> <env> <service> <expected-revision> <action-id> --dry-run
```

A deploy ID has 16 lowercase hexadecimal characters. An action ID has
the form `operator:123/1`. Reuse it only for the same request. If the
connection drops, repeat the request with `--status` to read the receipt
before retrying. An unfinished receipt needs investigation.

## Before a restart

Both the service and its registered machine must be active. Use plain
SSH and the deploy account. The host must match the machine name or its
registered shell address. The restart target is a systemd `logs.unit`
for a files service or a named `deploy.service` for Compose. The target
must be unambiguous. Set `restart: never` to exclude a service.

The [restart policy](../internal/cli/restart.go) also excludes protected
hosts. You can override a files unit under `guarded_restarts` in the
registry's `ops/review-policy.yaml`. Match the machine and user exactly.

```yaml
guarded_restarts:
  acme/staging/reports:
    machine: acme-staging
    user: deploy
    unit: reports.service
```

The host needs `flock` and `sync -f`. Under the lock, the marker must
still match the successful watch. The unit must be failed or its container
exited or dead. For a hung process, name a failing declared check with
`--unhealthy http`, `--unhealthy tcp` or `--unhealthy cmd`. Houseparty
reruns it under the lock. Production additionally requires a failing
health check. A configured [drain](deployments.md#let-a-worker-finish-before-restarting)
can run before restart.

## Before a restore

Enable `deploy.rollback` only if the previous release can safely run
against the current schema. A watched deployment can record the preceding
successful watch and its image or files revision under the deploy lock.
A completed rollback failure ties that evidence to the failed deployment.
A newer deployment supersedes it.

`restore-service` uses a retained archive or image on the host. The files
archive excludes `app.env`. That file stays in place and `after` runs again.
No local checkout is required. On production machines declare
`deploy.migrations` as repository-relative paths or globs, for example
`[db/migrations, "schema/*.sql"]`. Use `none` only if old revisions
always work with the new schema. Changed or unknown migrations block
a production restore.

## Before a guarded deployment

- **Files** use the full commit from `REVISION` as the expected revision.
  The new archive comes from the source branch or its pin. A unit is
  optional. Services with `env`, `secrets`, rollback or draining are
  ineligible. The deploy keeps both archives for undo.
- **Compose** uses the running image's commit label or commit tag. The
  deployment pins the branch tip in the shipped Compose files, pulls and
  starts the named service, then checks health. It requires a named
  service and rollback. It leaves logins and `app.env` unchanged.
  Migration commands, drains and dependency pull policies that prevent
  a safe undo can make the service ineligible.

`--undo` on a restore or guarded deployment puts back what that action
replaced. A newer deployment can prevent undo. For a failed restore or
deployment, check both the receipt and the health of the previous version.

## Read the result

| Exit | What to investigate |
| --- | --- |
| 3 | The failed action was undone |
| 4 | The restored Compose service is unhealthy |
| 76 | A newer deployment or unexpected revision |
| 79 | A prerequisite failed, such as a missing probe tool |
| 80 | Unfinished or ambiguous action receipt |
| 84 | Missing restore evidence, rollback material or matching revision |
| 85 | Ineligible target or unsupported deployment configuration |
| 87 | The production health check passed |
| 88 | Production migration safety could not be established |

## Hold a lock across checks

`--json --guard` opens a bounded session. Supply `--expect-unit` for
a named unit, using `compose:<service>` for Compose. Wait for the
`ready` receipt. Send newline-delimited `check` requests as needed,
then one `apply` or `status`. Supported actions can accept `undo` once.
Send `release` to close. Restart sessions last up to five minutes plus
the drain wait. Restore and deployment sessions last up to fifteen minutes.

`--on-box` runs on the registered machine itself. Use the deploy
account's `HOME` so the lock, markers and receipts match. Guarded
deployment uses a local clone under `~/.houseparty/checkouts` in this
mode. Retain receipts as long as an action can be retried.

[Restore implementation](../internal/cli/restore.go) · [Files deployment](../internal/cli/deployservice.go) · [Compose deployment](../internal/cli/deployservice_compose.go)
