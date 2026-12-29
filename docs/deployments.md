# Deploy a service and check the result

Each service can declare a `deploy` block. Choose a method, validate the
manifest and preview the exact service name. Here is a complete preview
from the Houseparty checkout after `make build`.

```sh
bin/houseparty --registry examples/registry deploy acme prod web --dry-run
```

Use exact project, environment and service names. Omitting the service or
passing an empty name stops the deployment. To preview all services with
a deploy block, run `houseparty deploy acme prod --all --dry-run`.

Houseparty checks the whole selection before starting. A registry error
or an inactive service or machine blocks the operation. Run
`houseparty validate` to locate registry errors. To resume a suspended
service, confirm the host and deployment settings and review its return
to active status in Git. Register a replacement for a retired service.

## Choose a method

| `deploy.method` | What runs | Where |
| --- | --- | --- |
| `compose` | Check the Compose project, pull images and run `docker compose up -d` | Remote host over SSH |
| `files` | Fetch a Git revision, send an archive and optionally run a hook | Local checkout and remote host |
| `render` | `render deploys create` with `--wait` and `--confirm` | Local Render CLI, targeting `deploy.service` or `provider_id` |
| `script` | `sh -c` with `deploy.command`, `deploy.path` and `deploy.env` | **Local machine running Houseparty** |

A script can invoke another deployment tool. Review it as executable code.
A dry run prints the plan and cannot predict side effects inside a script.
See the [deployment implementation](../internal/deploy/deploy.go).

## Deploy with Compose

Add this to a service reached over SSH. On the server, `/srv/acme` must
already contain the Compose project and its image configuration.

```yaml
deploy:
  method: compose
  path: /srv/acme
  service: app
```

`service: app` targets that Compose service. Omitting it targets the
entire stack. Compose can start dependencies of a named service too.
The targeted pull alone does not refresh their images.

### Environment files

With `env` or `secrets` configured, Houseparty writes `app.env` in the
deployment directory. It resolves [secret references](registry.md#keep-credentials-out-of-git)
locally, sends values over SSH standard input and replaces the file via
a temporary file and rename. The mode is `0600`. It leaves the bootstrap
`.env` alone. Have the Compose service load `env_file: app.env`.
Values defined under Compose `environment` take precedence.

Houseparty manages the whole file. Keep manual edits elsewhere. Quote
literal YAML values as strings. The generated file escapes quotes, dollar
signs, backslashes and line breaks. To give a worker a subset of keys,
add `env_files` under `deploy` and have the worker load `worker.env`.

```yaml
env_files:
  worker.env: [QUEUE_URL, WORKER_TOKEN]
```

Each key must appear under `env` or `secrets`. Use plain file names
distinct from `app.env` and any `deploy.files` destination. The subset
files have the same permissions as `app.env`.

### Private images and additional files

These optional settings go inside the Compose `deploy` block.

```yaml
registry:
  host: ghcr.io
  username: acme-deploy
  password: vault://secret/acme/staging#registry_token
files:
  - src: files/compose.override.yaml
    dest: compose.override.yaml
    mode: "0644"
```

Relative source paths start at the manifest's directory. Destinations
must stay under `deploy.path`. Files default to mode `0644`.
Houseparty reads files and resolves credentials before sending them.
The host writes environment files, copies additional files and runs
`docker login --password-stdin` before the Compose check. A failed
check can therefore leave updated files and Docker credentials on
the host. Protect the deploy account and its Docker configuration.

### Database migrations

Set `deploy.migrate` to a one-shot Compose service such as `migrate`.
Houseparty pulls the images and runs `docker compose run --rm migrate`
before starting the new version. A failure stops the rollout. Put the
migration service behind a Compose profile to keep a normal `up` from
starting it again.

**Keep migrations compatible with the previous release.** Rolling back
the app leaves the database schema in place. Stop using a column in one
release and remove it in a later release.

## Deploy files from Git

This service fragment ships committed files. Use Git 2.40 or newer on
the deploying machine.

```yaml
name: reports
role: worker
connect: ssh
host: reports.example.com
user: deploy
source:
  repo: https://github.com/example-org/reports.git
  branch: main
  revision_from: file
deploy:
  method: files
  checkout: ~/code/reports
  path: /srv/reports
  paths: [":(glob)*.py", lib, scripts]
  run_as: reports
  after: python3 scripts/refresh.py
```

1. Houseparty fetches `origin/main` in `checkout`. It archives the branch
   tip, independent of uncommitted work. To pin a reviewed commit, set
   `source.revision` to its full 40-character ID. The branch must contain it.
2. It transfers and checks the archive, then unpacks into `path` as
   `run_as` using `sudo -n`. Omit `run_as` to use the SSH account.
   The archive includes a `REVISION` file for `provenance`.
3. It writes configured environment values to `app.env` and runs `after`
   in `path` as the same user. If the hook fails, the files are already
   present. Consider whether it is safe to repeat the hook on rollback.

An empty `paths` selection ships the tree. Git pathspec `*.py` also
matches subdirectories. Use `:(glob)*.py` for top-level files only.

## Watch a deployment

Start with a meaningful health check on the service. Only set `rollback`
if it is safe to run the previous version again.

```yaml
health:
  cmd: curl -fsS -o /dev/null http://127.0.0.1:8080/healthz
deploy:
  method: compose
  path: /srv/acme
  service: app
  rollback: true
```

`health.http` and `health.tcp` probe from your machine. `health.cmd`
runs on the host for SSH services and locally otherwise. Check that the
probe runs from the right place and that its tools are installed.

For a real staging target, preview with
`houseparty deploy acme staging web --watch=5m --dry-run`.
Removing `--dry-run` deploys and keeps the command in the foreground.
The default `--watch` window is 15 minutes with probes every 15 seconds.
Three consecutive unhealthy results fail the watch. A failed probe while
SSH is unreachable does not count. Prolonged loss of contact or a newer
deployment can make the result inconclusive.

| Exit | Meaning |
| --- | --- |
| 0 | Watch passed |
| 1 | Deployment failed |
| 3 | Watch failed and the previous version is healthy after rollback |
| 4 | Rollback failed or the previous version is unhealthy |
| 5 | Watch inconclusive |
| 6 | Watch failed without a revert |
| 7 | Deployment deferred while the service still had work |

## What rollback can restore

Rollback is opt-in for `compose` and `files` and needs a health check.
Install `flock` on the target. Houseparty reads the previous revision
and checks it again under the service lock before changing the service.
If another deployment replaced it while you waited, preview the new
state before retrying. The lock and deploy ID cover one service and SSH
account. Coordinate changes to shared Compose dependencies separately.

Houseparty probes every three seconds for up to a minute after the
attempt, even when the command failed. If the service stays healthy,
the command’s own outcome stands. If health never recovers, it attempts rollback. A failed watch
can also trigger rollback. A per-service lock and deploy marker protect
a newer deployment from an older watch.

- **Files** require the previous commit in the local checkout. Houseparty
  sends that archive and reruns the configured secrets, pruning and hook.
- **Compose** requires the previous image IDs on the server. Houseparty
  retags them and starts Compose with `--pull never`. For a named service
  it also attempts to restore dependencies whose images changed. A
  whole-stack rollback can rerun one-shot services included in the stack.

If your application has database migrations, review compatibility before
enabling rollback. Houseparty cannot reverse a schema change. For a files
deployment, set `deploy.migrations` to repository paths or globs such as
`[db/migrations, "schema/*.sql"]`. When these files change or the
comparison fails, a failed health check requires manual recovery.

Compose images alone cannot prove the contents of those paths. If you
declare migration paths or configure `deploy.migrate`, a failed Compose
rollout needs manual recovery. Set `deploy.migrations: none` only when
you have established that the previous version can safely use the new
schema. Without either setting, enabling rollback assumes compatibility.

A first deployment may have no previous version. If a Compose project
cannot be read because a file this deployment supplies is missing,
Houseparty warns and proceeds without a rollback target. Other failures
to read the previous version stop the deployment.

Render and script deployments have no automatic rollback. Check the
[deployment history](history.md) and verify health after a failure.

## Let a worker finish before restarting

A service can provide a `restart` block with drain, readiness and resume
commands or endpoints.

```yaml
restart:
  drain: {cmd: queue drain}
  ready: {url: http://127.0.0.1:9000/drain}
  resume: {cmd: queue resume}
  wait: 10m
```

The host needs `flock`. The drain request has ten seconds to answer.
Houseparty checks readiness every five seconds. Return JSON such as
`{"ready":false,"running":2,"detail":"finishing jobs"}` with `ready`
first. A stopped process counts as ready. A service that never answers
the drain request gets no wait.

If work remains at the deadline, a regular deployment resumes the
service and exits 7. `--force` overrides that protection. Rollback skips
draining. A deploy calls `resume` when it ends, so start the new process unpaused.

## Review cleanup separately

- **`deploy.prune`** deletes the listed paths relative to a files
  deployment directory just before unpacking. Other stale files remain.
- **`deploy.retire`** deletes exact absolute paths after a successful
  files or Compose deployment. Directories are removed recursively.
  A watch delays retirement until it passes. Review every path in the
  dry run, including paths that may require `sudo -n`.
- **Old Compose images** can be removed after a successful watch or the
  health check for rollback. Houseparty retains images used by running
  or stopped containers and the three newest others per eligible
  repository. Cleanup covers the Compose project even on a named
  deployment. Volumes are preserved. [Image cleanup rules](../internal/deploy/images.go)
  describe which untagged images qualify.

[Check the history](history.md) · [Security](../SECURITY.md)
