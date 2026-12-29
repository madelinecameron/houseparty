# houseparty

Manage services across providers from one Git-backed registry. Houseparty is a
Go CLI and a local MCP server. It reads YAML manifests, compares them with
Tailscale and cloud inventory, and builds connection and deployment commands.

## Install

Use Go 1.26.12 or newer. From a checkout, run `make build` to produce
`bin/houseparty` or `make install` to install into `~/.local/bin`.
To install directly into your Go binary directory, run

```sh
go install github.com/madelinecameron/houseparty/cmd/houseparty@main
```

## Try the example registry

Run these commands from the repository root to inspect two fictional projects
and preview a deployment. No cloud account or live registry is required.

```sh
make build
export HOUSEPARTY_REGISTRY="$PWD/examples/registry"
bin/houseparty validate
bin/houseparty ls
bin/houseparty find acme prod
bin/houseparty deploy acme dev --dry-run
```

Keep your own infrastructure manifests in a separate private Git repository.
Set `HOUSEPARTY_REGISTRY` to its directory or use `houseparty config init`.
Flags take precedence over environment variables, then
`~/.houseparty/config.yaml`, then defaults.

**Trust boundary.** A registry can describe commands to execute and files to
replace. Review changes before running them. Keep credentials in secret stores.
Treat plain environment values, logs and inventory output as visible to the
caller. See [Security](SECURITY.md) before connecting an MCP client.

### Notifications

Configure the notifier in `~/.houseparty/config.yaml`. The `none` backend
disables delivery. The default `mailbox` backend uses `MAILBOX_TOKEN` and
either `MAILBOX_URL` or the address of a registered mailbox service.
For a webhook, set a destination that you trust with deployment details.

```yaml
notifier:
  backend: webhook
  webhook_url: https://hooks.example.com/houseparty
```

## The registry

One YAML file per environment, at `<registry>/<project>/<env>.yaml`. The loader
skips `ops/` at the registry root and any `tests/` directory, which hold policy
files and fixtures ([internal/registry/load.go](internal/registry/load.go)):

```yaml
project: acme
env: prod
owner: operator
stack: standard-web
services:
  - name: web
    role: app
    provider: hetzner
    connect: tailscale-ssh          # how `join` reaches it
    host: acme-prod-web          # MagicDNS short name
    provider_id: "90000001"         # correlates registry <-> live for reconcile
    tags: [tag:acme, tag:prod, tag:web]
    deploy: { method: compose, path: /srv/acme, service: app }
    source:                         # what `provenance` compares against
      repo: git@github.com:example-org/acme.git
      branch: main
      revision_from: image-label    # image-label | render-api | file
      container: app

  - name: db
    role: postgres
    provider: render
    connect: provider-api           # managed, no shell
    connection_secret: render-env://srv-acme/DATABASE_URL   # a POINTER, never a value
    backups: { schedule: daily, retention: 14d }
```

**Connect methods** are an explicit enum so heterogeneous infra unifies under one
`join` verb:

| `connect`       | `join` does…                              |
|-----------------|-------------------------------------------|
| `tailscale-ssh` | `tailscale ssh user@host` (keyless, ACL'd) |
| `ssh`           | plain `ssh`                               |
| `render-ssh`    | `render ssh <srv-id>`                      |
| `provider-api`  | opens `psql`/`redis-cli` via a resolved secret (managed data services) |

**Secrets are always pointers**, resolved at call time and never persisted:
`op://…` (1Password), `render-env://SERVICE/VAR`, `vault://MOUNT/PATH#FIELD`
(HashiCorp Vault KV, v1 or v2), `env://VAR`, `file://path`. This keeps the
registry safe to commit and safe to hand an agent.

Vault reads `VAULT_ADDR`, a token from `VAULT_TOKEN` or `~/.vault-token`, and
`VAULT_NAMESPACE` when set.

The accepted schemes are exactly what the resolver chain in
`internal/secrets` implements — `Validate` derives its list from them, so a
pointer no resolver handles fails when you write the manifest rather than when
you deploy it.

A service's `secrets:` map is how an app gets them. Each key is the environment
variable name (so it must match `[A-Za-z_][A-Za-z0-9_]*`), each value a pointer:

```yaml
  - name: web
    deploy: { method: compose, path: /srv/acme, service: app }
    secrets:
      STRIPE_KEY: vault://secret/acme/prod/stripe#secret_key
      SENTRY_DSN: op://infra/acme-sentry/dsn
```

On a compose deploy, houseparty resolves every pointer on your machine and
replaces `<deploy.path>/app.env` on the box (mode 0600, written to a temp file
and renamed) before the pre-flight, pull and `up`. If any pointer fails, the
deploy stops before anything on the box changes, naming the key and scheme. The
values only travel over the ssh session's stdin: never argv, logs, `--dry-run`
(which lists the keys), or MCP output. `app.env` belongs to houseparty and is
rewritten whole on every deploy; the bootstrap's `.env` is left alone.

Values are written double-quoted with `\`, `"`, `$`, newlines and carriage
returns escaped, so multiline values and values containing `$` arrive
verbatim. The compose file has to load `app.env` into the container — the
`standard-web` stack does (`env_file` with `required: false`, which needs
Docker Compose 2.24+). A key the compose file also sets under `environment:`
is shadowed by it, because compose gives `environment:` precedence.

Configuration that is not a secret goes in `env:`. Use it for URLs, bucket
names, model names, flags and ids, so they do not have to live in Vault:

```yaml
  - name: queue
    deploy: { method: compose, path: /srv/queue, service: queue }
    env:
      QUEUE_LISTEN: ":8080"
      QUEUE_API_URL: "http://api:8080"
    secrets:
      QUEUE_DATABASE_URL: vault://secret/acme/prod/queue#database_url
```

Each key is an environment variable name and each value is written as it is.
A deploy puts `env:` and `secrets:` in the same `app.env`, sorted by key and
encoded the same way. If you move a key from `secrets:` to `env:` with the
same value, `app.env` does not change by one byte. A service with only `env:`
still gets an `app.env`.

Validation rejects an `env:` value that is a secret pointer, that looks like a
raw secret (a URL with a password in it), or that has a line break. A key
cannot be in both maps. An empty value is allowed. Values are strings, so quote
ones that YAML could read as another type, such as `"true"` or `"8080"`.
`houseparty find` shows `env:` values, because they are not secret.

A compose service can also give a container only some of its keys.
`deploy.env_files` names more env files, each holding only the keys listed:

```yaml
    deploy:
      method: compose
      path: /srv/records
      service: mcp
      env_files:
        mcp.env: [RECORDS_TEAM_TOKEN]   # not the database URL in app.env
    secrets:
      RECORDS_TEAM_TOKEN: vault://secret/acme/prod#team_token
      DATABASE_URL: vault://secret/acme/prod#database_url
```

Each file is written next to `app.env` the same way: in `deploy.path`, 0600,
temp file then rename, values only on stdin, keys only in `--dry-run` and MCP.
Each pointer resolves once even when several files use it. The compose file
loads the subset with `env_file: mcp.env` on that service. Validation checks
that every key is in `env:` or `secrets:`, that each name is a plain file name, and that
none is `app.env` or a `deploy.files` destination.

#### Database migrations

`deploy.migrate` names a one-shot compose service that applies the database
migrations:

```yaml
    deploy:
      method: compose
      path: /srv/api
      service: api
      migrate: migrate
```

A deploy pulls the images, runs `docker compose run --rm migrate`, and only
then starts the new version. The old version serves until the migration is
done. If the migration fails, the deploy fails and the old version keeps
running.

A rollback never runs `migrate`: it starts the previous version on the new
schema. So a migration must work with the version before it. To drop a column,
stop using it in one release and drop it in the next.

Put the compose service behind a profile, so that `up` does not start it:

```yaml
services:
  migrate:
    profiles: [migrate]
    image: ${APP_IMAGE}
    command: ["migrate"]
    env_file: app.env
```

#### Private registries and extra files

A compose deploy can also log in to a private registry and ship files that
live beside the manifest:

```yaml
    deploy:
      method: compose
      path: /srv/acme
      service: app
      registry:
        host: ghcr.io
        username: acme-deploy            # plain text
        password: vault://secret/acme/prod#ghcr_token   # a pointer
      files:
        - src: files/docker-compose.override.yml   # relative to this manifest, or absolute
          dest: docker-compose.override.yml        # relative to deploy.path
        - src: files/tbot.yaml
          dest: tbot/tbot.yaml
          mode: "0600"                             # octal, default 0644
```

Before the pre-flight, the box writes `app.env` and then each file into
`deploy.path` (temp file + rename, parent directories created), and runs
`docker login <host> -u <username> --password-stdin`. Everything travels on the
one ssh session's stdin, so the password is never in an argv. As with secrets,
the password resolves and every file is read before the box is touched;
`--dry-run` and MCP list the destination paths, modes and sizes and the
registry host and user, never the password. Docker keeps the login in
`~/.docker/config.json` of the deploy user on the box.

`docker compose` merges `docker-compose.override.yml` (or
`compose.override.yaml`) sitting next to the compose file into every command
run without `-f` — including the deploy's `up --dry-run`, `pull` and `up` — so
a project adds sidecars, ports or environment there without forking the stack's
compose file. A deploy that names one compose service (`deploy.service`) pulls
only that service; `up` starts what it `depends_on` but does not refresh those
images, so a sidecar that tracks a moving tag needs a whole-stack deploy (no
`deploy.service`) or a registry service of its own.

Validation checks that the registry has a host, a username and a resolvable
password pointer, that each `src` exists, and that each `dest` stays inside
`deploy.path` (relative, no `..`, not `app.env`). A YAML file in the registry
that a `src` points at is not parsed as a manifest.

#### Files deploys

`method: files` ships committed files from a git repository to a directory on a
box, for services that are a set of scripts rather than a container:

```yaml
  - name: report-scripts
    connect: ssh
    host: 192.0.2.20
    user: operator
    ssh_jump: root@jump-host             # ssh -J; connect: ssh only
    source:
      repo: https://github.com/example-org/report-scripts
      branch: main
      revision_from: file
    deploy:
      method: files
      checkout: ~/code/reports/scripts                                 # local clone; ~ is your home
      path: /home/reports/.reports/scripts                              # on the box
      paths: [":(glob)*.py", collectors, lib, cron, deploy]      # git pathspecs; empty ships the tree
      run_as: reports                                                  # sudo -n -u; empty = the ssh user
      after: python3 deploy/cron_sync.py --apply                      # runs in path, login shell
```

On your machine houseparty runs `git fetch origin <branch>` in `checkout` and
archives the tip of `origin/<branch>` with `git archive`, adding the commit as
`REVISION`. The working tree is never read, so the checkout can be on any
branch with uncommitted work. The tar goes over the ssh session's stdin to a
temp file, is size-checked, and is unpacked into `path` as `run_as`. Then
`after` runs in `path` as `run_as`. If the fetch or archive fails, the box is
not touched. If `after` fails, the files are already in place and the deploy
reports the failure.

A files service can have `secrets:`, the same pointer map as a compose
service. houseparty resolves them on your machine and the box writes them to
`<path>/app.env` (mode 0600, owned by `run_as`), after the unpack and before
`after`. The same rules apply: values travel only on stdin, `--dry-run` lists
the keys, a failed pointer stops the deploy before the box is touched, and
`app.env` is replaced whole on every deploy. Plain `env:` values are written
to the same file. `after` is where the service reads it, or moves it to
wherever the service expects its env file.

Files removed from the repository are not removed from the box unless you
list their directories in `prune`:

```yaml
    deploy:
      method: files
      path: /home/reports/doctor
      prune: [src, deploy, docs]    # deleted in path before the unpack
```

Each `prune` entry is relative to `path` and deleted as `run_as` once the whole
archive has arrived, just before it is unpacked. Anything not listed, such as a
`.venv`, is kept. A plain `*` in
a git pathspec also matches `/`, so `*.py` ships every `.py` file in the tree;
use `:(glob)*.py` for the top level only. Making the archive needs git 2.40 or
later on the deploying machine.

With `source.revision_from: file`, provenance reads `<path>/REVISION`, through
`sudo -n -u <run_as>` when `run_as` is set.

To ship one reviewed commit instead of the tip, set `source.revision` to its
full 40-character id. The deploy fetches `origin/<branch>`, refuses the commit
before the box is touched unless the branch contains it, and ships it with it
as `REVISION`. provenance then compares the running revision with the pin, not
the tip. A rollback still ships what ran before.

#### Retiring old paths

When a service moves to a new way of running, the old one leaves files outside
`path`: env files, systemd units, a token. List them in `retire`, on a
`compose` or `files` deploy, and the deploy deletes them:

```yaml
    deploy:
      method: compose
      path: /srv/core
      retire:
        - /etc/acme/core.env
        - /etc/systemd/system/render-env.service
        - /opt/render-env
```

The paths are deleted after the deploy has succeeded and, with `rollback`,
after the health check has passed. A failed or rolled-back deploy deletes
nothing. The delete runs as the ssh user and goes through `sudo -n` only for
what that user cannot remove. A path that is already gone is skipped, so the
list can stay until you clean it up. `--dry-run` prints the paths.

Each entry is one exact absolute path; globs are not expanded and a directory
is deleted with its contents. `houseparty` refuses entries that are too broad:
a top-level directory, a direct child of `/etc`, `/usr`, `/var`, `/home` and
the like, anything under `/proc`, `/sys`, `/dev` or `/boot`, anything in a
`.ssh` directory, and `path` itself or a directory above it. Use `prune` for
files inside `path` of a files deploy.

#### Old images

After a healthy `compose` deploy (a passed `--watch`, or with no watch the
health check that `rollback` runs), houseparty removes the old images of the
repositories of the compose project's containers
(`ghcr.io/example-org/api`, say) from the box, with
`deploy.service` set too. An untagged image (a moving tag such as `:latest`
left it behind) counts as one of a repository's images when its
`org.opencontainers.image.source` label, entrypoint and command match the
image a container of that repository uses; an untagged image without that
label is never removed. Tagged and untagged images count together: it keeps
each image a container uses, running or stopped, and the newest 3 others, and
removes the rest with a plain `docker rmi`: a tagged image by its tags in the
repository, an untagged one by id. An image also tagged in another repository
keeps those tags and stays. It never prunes and never touches volumes. A failure is a warning and does not
change the deploy's result. `--dry-run` names the step. See
`deploy.BuildImageCleanup`.

#### Rollback

Rollback is opt-in per service with `deploy.rollback: true`. It works for
`files` deploys and for `compose` deploys, of one `deploy.service` or of the
whole stack, and it needs a `health` check:

```yaml
  - name: api
    health:
      cmd: curl -fsS -o /dev/null http://127.0.0.1:8080/healthz   # runs on the box
    deploy:
      method: files
      rollback: true
```

Before the deploy, houseparty reads what the service runs now: the commit in
`<path>/REVISION` for files, the container's image id for one compose service,
or every service's image id for a whole-stack compose deploy (one-shots that
have exited included, profiled services left out, since a whole-stack `up` does
not start them). After the deploy, whether or not its command succeeded, it
probes the health check for up to 60 seconds, every 3 seconds. A compose `up`
that stops on a failed one-shot gate has often already stopped the app, so a
failed command is checked too. When the service is healthy, the deploy's own
result stands. `health.http` and `health.tcp` are probed from your machine;
`health.cmd` runs on the box for a service reached over ssh, and locally
otherwise. If the service never passes, houseparty redeploys what ran before:

- **files**: the previous commit's archive from the local checkout, with the
  same `secrets`, `prune` and `after`. The checkout must still have that
  commit.
- **compose**: `docker tag <previous image id> <the service's image>`, then
  `docker compose up -d --pull never <service>`. The tag stays on the previous
  image until the next deploy pulls, so an `up` or a timer's `docker compose
  run` afterwards starts what the service was rolled back to. `up` of one
  service also recreates the services it depends on whose image changed, so
  houseparty reads every service's image id (profiled ones included) before
  the deploy and again right after it. Each other service whose id changed goes
  back with the named one: its previous image is tagged as its image the same
  way, then one `docker compose up -d --pull never <service>` recreates them
  all. A service the deploy did not replace (a database, say) is left alone. If
  the second read fails, houseparty warns and puts back the named service alone.
- **compose, whole stack**: each service's previous image id is tagged as its
  current image ref (read from its container), then `docker compose up -d
  --pull never` brings the stack up. The tags stay on the previous images here
  too. One-shot services go back too, so a gate or migration runs again on its
  old image, and `up` waits for it the same way the deploy did.

The deploy is recorded as failed either way. When the rollback worked, the
history record has `rolled_back: true`, `rolled_back_to` and `rolled_back_at`, `houseparty
history` shows it as `rolled back`, and the metric's `outcome` label is
`rolled_back` rather than `failed`. Then houseparty checks health again and
says if the old revision is unhealthy too. A first deploy, or a box with no
`REVISION`, has nothing to go back to and just fails. A deploy whose command
failed but whose service stays healthy (a pre-flight abort, a failed pull)
does not roll back.

Rollback is off by default because redeploying the old revision runs its
`after` again, and that is not safe for every service (an old migration, for
instance).

#### Watching a deploy

`houseparty deploy <project> <env> [service] --watch` keeps probing the
health check after the deploy, every 15 seconds for 15 minutes
(`--watch=5m` sets the window). It runs in the foreground; the CI deploy
job runs it after a merge.

- 3 unhealthy answers in a row fail the watch. A probe that fails while the
  box is also unreachable over ssh does not count; if that lasts to the end,
  the result is inconclusive.
- A failed service with `deploy.rollback: true` is rolled back. Any other
  service, and render or script deploys, is reported and left as it is.
- Before it reverts, the watch checks the box still runs the revision it
  shipped. Each deploy writes a marker on the box
  (`~/.houseparty/deploys/<project>.<env>.<service>.marker`); a newer deploy
  ends the older watch. Deploys and rollbacks take a per-service `flock`
  next to it, and a rollback re-reads the marker while holding it.
- `deploy.retire`, the removal of old images and SHIPPED wait until the
  watch passes.
- `--notify <address>` (repeatable) sends one `DEPLOY_RESULT`
  message per service when the watch ends: `result`, `reason`, `service`,
  `revision`, `rolled_back_to`, `health_excerpt`, `history_id`, `pr_url`
  and `work_ref` (from `--work-ref`). A failed send is only a warning.
- Repeat `--work-ref` to record several work links. `--pr-url` keeps the
  deployed pull request separate from the work item. A pull request supplied
  on its own also serves as the work reference.
- The result is a second local history record (`kind: watch`, `deploy_id`),
  and one sample of `houseparty_deploy_watch_total{project,env,service,result}`.
  Poppy gets the original deploy record with its updated `watch` field, and,
  when the watch rolled back, `rolled_back`, `rolled_back_to` and
  `rolled_back_at`. `houseparty history --local --json -n 0` reads the same
  joined records from the local log.

Exit codes: 0 passed, 1 deploy failed, 3 rolled back and healthy, 4 rollback
failed or the old revision is unhealthy too, 5 inconclusive, 6 failed with
no revert, 7 deferred (below).

#### Letting a service finish its work

A service that loses work when it stops declares a `restart:` block. Before a
deploy over ssh, or a `restart-service --unhealthy`, houseparty tells it a
restart is coming and waits for it, on the box and holding the deploy lock:

```yaml
restart:
  drain: {cmd: queue drain}                # or {url: http://127.0.0.1:9000/drain}
  ready: {url: http://127.0.0.1:9000/drain}
  resume: {cmd: queue resume}
  wait: 10m                                  # the default
```

1. `drain` (a command, or a POST to the URL) tells the service to take no new
   work. A command answers by finishing within 10 seconds, a URL with a 2xx.
   A service that does not answer gets no wait.
2. Every 5 seconds houseparty asks `ready` (a command's output, or a GET) for
   `{"ready": bool, "running": n, "detail": "..."}`, with `ready` as the first
   key, and prints each new answer. A failed command or a non-2xx answer is
   not ready. A unit or container that stops by itself counts as ready.
3. When it is ready, or `wait` ends, the deploy or restart goes on with the
   service's normal stop signal and time limit.
4. A restart that does not go ahead calls `resume`. A deploy calls `resume`
   when it ends, whatever happened, because a deploy that changes nothing
   leaves the old process running. The new process must start unpaused.

A drained deploy needs `flock` on the box. When `wait` ends with work still
running, a deploy calls `resume`, changes nothing and exits 7 (deferred); `--force` deploys anyway. A
`restart-service --unhealthy` restarts anyway. A unit that has already failed
or exited is not drained, and a rollback does not drain. Each drain writes
`houseparty_drain_total` and `houseparty_drain_wait_seconds` with a `result`
of `ready`, `exited`, `timeout` or `no_answer` (`internal/metrics`). The shell
is `drainStep.shell` in `internal/cli/drain.go`.

#### Guarded service restart

`houseparty --json restart-service <project> <env> <service> <expected-deploy-id> <action-id>`
restarts one service through its existing deploy SSH account. Use the
trusted registry checkout. A service may be restarted when it and its machine
are registered and active. Its `host` must be the machine's name
or the `host` of the machine's `role: machine` entry. The command restarts the systemd unit
in `logs.unit` of a files deploy, or the one compose service `deploy.service`
of a compose deploy names. It never restarts the `vault` and `proxmox`
machines of `infra/prod`, or a service with `restart: never`. The rules are in
`restartPolicy.target` in `internal/cli/restart.go`.

A `guarded_restarts` entry overrides the unit of a files deploy. It names the
exact service, machine and user:

```yaml
guarded_restarts:
  example/internal/search:
    machine: search-box
    user: deploy
    unit: search.service
```

A watched deploy on the same account must finish with a passing probe first.
The guard acquires the deploy lock without waiting and checks the marker under
that lock. Without a flag, the unit must be `failed` or the container `exited`
or `dead`. For a service that runs but is hung, pass `--unhealthy http|tcp|cmd`
to name its failing health check; the box runs that check again under the lock
and refuses when it passes.

On a machine of class `production` the health check must fail as well, so a
repair never interrupts a working customer service. Under the lock the box
runs the `--unhealthy` check, or without it every declared `health` check, as
the deploy watch does (`internal/health/health.go`). When they all pass, the
command changes nothing and exits 87. A box that lacks `curl` or `nc` for a
check exits 79. A production service with no health check is not restarted. A service with a `restart:` block is drained first
(see above). The receipt of a `restart-service` without `--guard` names the
drain's result in `drain`; the `--guard` session's receipts do not. The guard stores the action ID's
receipt before it restarts. Repeat the exact request with
`--status` to look up the receipt without acting. An applied receipt includes
`applied_at`. A missing receipt with the matching passed marker reports
`not_applied`. An interrupted effect or ambiguous receipt requires
reconciliation.

The caller checks the incident, authorization and limits, and verifies service
health after the restart. The command uses the account's existing permissions.
A restartable target needs `flock` for deploy and restart and `sync -f` to
persist restart receipts. Keep the receipts for as long as the caller may
reconcile or replay those action IDs.

For an Operator provider session, pass `--json` and append
`--guard --expect-unit <unit>` to the same command. A compose target's unit
is `compose:<service>`. The box holds the canonical
lock throughout the session and bounds the session to five minutes with
`timeout`, extended by the service's drain `wait`. The first JSON line has state `ready`. Send a newline-terminated
`check` to recheck the marker and get another `ready` receipt with the same
binding. Send at most one `apply` or `status` for the action receipt, and send
`release` to close the session. This lets the client obtain evidence and
verify the effect while the lock is held. If the result is uncertain, look up
the action receipt before attempting another restart.

Append `--on-box` when the command already runs on the service's machine, such
as from a root-owned wrapper. It runs the same box commands there without ssh,
and refuses when the host's name is not the service's `machine`. The lock,
marker and receipts are read from the `HOME` of the account that deploys the
service, so set `HOME` to that directory.

### Guarded rollback evidence

For a service restart-service may restart, a watched deploy with rollback enabled
can capture its predecessor under the canonical deploy lock. The revision is
the commit of a files deploy and the image id of a compose service, which a
passed watch writes to the marker. The installed
revision must match the preceding passed watch for the exact service and
unit. Houseparty binds the full revision and predecessor attempt to the
new deployment before replacing the marker.

If the new watch ends in a rollback failure, Houseparty finalizes the
evidence under that lock and binds it to the original deploy and watch
timestamp. The per-service record is private to the deploy account. A newer
deploy takes precedence, and a pending record cannot establish a completed
failure. `restore-service` reads it.

A files deploy of such a service also keeps the archives it shipped, for the
new revision and the one it replaces, in
`~/.houseparty/deploys/<service key>.archives` on the box. They never hold
`app.env`. A failure to keep one prints a warning and does not fail the deploy.

#### Guarded restore

`houseparty --json restore-service <project> <env> <service> <expected-deploy-id> <action-id>`
puts a service back on the revision that ran before a failed deploy, when the
deploy's own rollback failed. It covers the services `restart-service` covers,
and needs `deploy.rollback: true`. It takes the revision from the box: the kept
archive for files (`app.env` stays as it is, and `after` runs again), the image
for compose. It needs no checkout and no secrets.

It changes nothing and exits with:

| code | when |
|---|---|
| 76 | the box names a newer deploy |
| 84 | rollback is off; no finished rollback failure or last good revision is recorded for the deploy; the archive or image is gone; or the service no longer runs what was read before the lock |
| 85 | the service is not one `restart-service` covers |
| 88 | on a `production` machine: `deploy.migrations` is not set, or the failed deploy may have changed a file it names |

`deploy.rollback: true` is the statement that an old revision is safe to run
again, so leave it off for a service whose migrations are not. On a
`production` machine, `restore-service` also needs `deploy.migrations`: the
path globs of the files in the repo that change the database, or `none` when
old revisions always run on a newer one.

```yaml
    deploy:
      method: files
      rollback: true
      migrations: [db/migrations, "schema/*.sql"]
```

A glob is relative to the repo root, as git prints paths, and matches a file
or a directory it is in. Each deploy of the service records in the box's
marker whether the commit it ships changed a matching file since the commit it
replaced. A files deploy diffs the two commits in its checkout. A compose
deploy reads the source commit before and after, as `provenance` does, and
asks GitHub which files changed between them (`migrationsMark` and
`composeMigrations` in `internal/cli/restore.go`). A guarded compose
`deploy-service` asks GitHub the same about the expected commit and the
branch tip (`composeMigrationsMark` in `internal/cli/deployservice_compose.go`). When a commit cannot be
read, the marker says unknown and a production restore exits 88.

`--undo` puts back the revision the same action replaced. `--status` reads the
receipt: `not_applied`, `applied` or `undone`. Repeating an action returns its
receipt. When the restore command itself fails, the replaced revision is put
back at once, the receipt says `undone` and the exit code is 3. When that fails
too, the receipt stays unfinished and every later call exits 80, for a person
to look at. The marker stays as the failed deploy left it, so the next deploy
has no recorded predecessor until a watched deploy passes.

`--guard --expect-unit <unit>` holds the lock for a session of up to fifteen
minutes, with the same lines as `restart-service --guard`, and `undo`, once.
Receipts name the restored `revision` and the `replaced` one. `--on-box` works
as it does for `restart-service`.

#### Guarded deploy

`houseparty --json deploy-service <project> <env> <service> <expected-revision> <action-id>`
ships what `deploy` ships for a `deploy.method: files` service (the tip of
`origin/<source.branch>`, or `source.revision` when the service pins one), and
runs its `after`. It covers the services `restart-service` may act on,
including files services with no unit. It exits 85 for a files service that
declares `secrets` or `env`, `deploy.rollback` or a `restart:` drain: it
sends no `app.env` and runs no health check or drain.
`<expected-revision>` is the full commit in the service's `REVISION` on the
box now. When the box runs another one, it changes nothing and exits 76.

It fetches the archives of the branch tip and of the expected revision, and
keeps both beside the archives a files deploy keeps. It then writes the marker
as a deploy does. The receipt names the deployed `revision`, the `replaced` one
and the `deploy_id` of the deploy record. The record reaches the history and
Poppy like any deploy's, and so does the undo's.

`--undo` puts back the files of the replaced revision and deletes the ones
only the deployed revision has. It exits 76 when a newer
deploy has replaced this one. A deploy whose unpack or `after` fails puts them
back at once: the receipt says `undone` and the exit code is 3. `--status`,
replays and unfinished receipts work as they do for `restore-service`.
`--guard` opens the same session as `restore-service --guard`. Its `check`
confirms the box runs the replaced or the deployed revision. A service with a
unit also needs `--expect-unit <unit>`.

With `--on-box`, the command fetches into `~/.houseparty/checkouts/<service key>.git`.
It makes that clone on first use, with `source.repo` as its origin, because
`deploy.checkout` is a path on the machine that deploys by hand. See
`internal/cli/deployservice.go`.

A `deploy.method: compose` service takes the same command and flags, with
`--expect-unit compose:<deploy.service>` for `--guard`. Its
`<expected-revision>` is the full commit the running image was built from:
its `org.opencontainers.image.revision` label, or an image tag that is that
commit. The command pins the image of the branch tip in the compose files of
`deploy.files`, where they read `deploy.service`'s image from a variable
(`${APP_IMAGE...}`), as the CI deploy does. The tag keeps the running one's
form: `ghcr.io/example-org/acme:<sha>` becomes the same repository at
the tip's sha. It writes those files, pulls and recreates `deploy.service` as
`deploy` does, and waits for the health check. It does not write `app.env`
or log in to the image registry, so the box's `.env`, `app.env` and docker
login stay as they are. It exits 85 unless the service names one compose
service, sets `deploy.rollback`, and declares no `deploy.migrate` or `restart:`
drain. It also exits 85 when a service `deploy.service` depends on sets a
`pull_policy` that pulls an image already on the box (`always`, say): the
deploy pulls only `deploy.service`, and an undo could not put back a
dependency's new image or what it ran.

The receipt also names the pinned `image` and the `replaced_image` id.
`--undo`, and a deploy whose health check does not pass, put back the deploy
files it replaced and start the replaced image as `restore-service` does.
When that image fails its health check, the receipt says `undone_unhealthy`,
the record is a failure and the apply or undo exits 4. The record of a deploy
put back after a failed health check names the replaced image it rolled back
to. See
`internal/cli/deployservice_compose.go`.

### Machines, status and dependencies

A manifest can declare the machines it owns. A machine's name is its host
name and its tailnet name, and it is unique across the whole registry. A
manifest may hold machines and no services: an LXC, a dev VM, the Proxmox host.

```yaml
machines:
  - name: acme-core
    class: internal          # production | internal | infra | ci | dev | home
    provider: proxmox        # proxmox | vultr | hetzner | physical
    provider_id: "900"       # not needed for physical
services:
  - name: operations
    machine: acme-core   # provider and provider_id come from here
    host: core.example.ts.net      # still the address houseparty connects to
    depends_on: [acme/prod/queue]
  - name: doctor
    machine: reports-dev-machine
    logs: {unit: doctor.service}   # files deploys only; compose logs are derived
    checks:                        # read-only commands that can be run on it
      weekly-review-dry-run:
        cmd: python3 weekly_review.py --dry-run
        timeout: 60s               # at most 5m
        user: reports               # optional; defaults to the service's user
  - name: api
    provider: render               # no machine: keep provider and provider_id
    provider_id: srv-...
    status: suspended              # active (default) | suspended | retired
    status_reason: free tier ended
```

- A service with `machine:` must not set `provider` or `provider_id`; the loader
  fills them from the machine, so reconcile and cost see them as before. A
  declared machine with no service on it still counts as tracked.
- `depends_on` entries are `project/env/service` and must name real services.
- Each of a service's `checks` needs a `cmd`; its `timeout` is at most `5m`.
  A check runs on the service's host, as its `user` unless the check names one.
- `status: suspended` or `retired` needs a `status_reason`.
- `restart: never` keeps `restart-service` from restarting a service. A
  `restart:` mapping declares a drain instead (see Letting a service finish
  its work).
- Machines, services and named jobs can declare `status: suspended` with an
  optional `until` timestamp in RFC 3339 format. The deadline tells the
  Operator when to reconcile the hold. The registry continues to publish
  `suspended` until an updated manifest is approved and read.
- A manifest lists scheduled jobs under `jobs:`. For example, a `reports/prod`
  entry can name `refresh_cache` with selector `sched/reports/refresh_cache`.
  A systemd timer uses `timer/<machine>/<unit>`. The selector is the exact
  Operations job ID and must be unique across the registry.
- `ls --json` adds `machines` per env and, per service, `machine`, `helper`
  (a files deploy whose every path starts with `fleet-`), `status` (default
  `active`), `status_reason`, `depends_on`, `logs` and `checks`. `logs.compose_project`
  is the compose file's `name:` when the registry ships that file in
  `deploy.files`, otherwise the base name of `deploy.path`; `logs.compose_service`
  is `deploy.service`. A service with no compose deploy can declare both,
  as in `logs: {compose_project: clawband, compose_service: postgres}`.
- `ls --json` includes each job's name and the status fields for jobs,
  machines and services. An omitted status defaults to `active`. A deadline
  appears as `until` when declared.

### Preview lifecycle

Disposable environments declare their expiry and exact cleanup command in the
reviewed manifest. Houseparty never infers disposability from a provider name
or from “not prod.” Commands are argv arrays rather than shell fragments, and
credentials stay in the reaper process environment.

```yaml
project: acme
env: pr-123
lifecycle:
  kind: preview
  expires_at: "2026-08-31T18:00:00Z"
  auto_reap: true
  reap:
    argv: [render, services, delete, srv-preview-123, --confirm]
services:
  - name: web
    role: app
    provider: render
    connect: render-ssh
```

`houseparty reap --expired` is a plan. Add `--execute` only in the scheduled
reaper or an explicit operator action. Bulk reaping selects expired manifests
with `auto_reap: true`; a named expired preview can still be cleaned up when
automatic reaping is disabled. A successful cleanup removes that environment's
manifest, leaving a reviewable registry deletion and preventing repeat cleanup.
The example systemd unit and timer in `deploy/` run the check every fifteen
minutes.

## Commands

**Read the registry**

| Command | What it does |
|---|---|
| `ls [project]` | list projects/envs/services |
| `find <p> <e> [svc]` | full details for an env or service (`--json` supported) |
| `tags [p] [e]` | derive per-host Tailscale tags + an ACL snippet |
| `config [init]` | show/scaffold configuration |
| `workplace-protocols [--file] [--write]` | discover the shared workplace-protocols.yaml and self-configure from it |

**Reconcile intent against reality** — each diffs the registry against a different
slice of the world, and all are read-only. Scoping one to a project narrows what
is *reported*, not what counts as known: the live sweep is always global, so
another project's resources are never mistaken for untracked or orphaned.

| Command | Diffs | Against |
|---|---|---|
| `validate` | manifests | the schema (use in CI) |
| `status [p] [e]` | services | Tailscale nodes + provider inventory |
| `cost [p] [e]` | spend | provider inventory, priced; flags orphans (`--orphans`) |
| `provenance [p] [e] [svc]` | deployed revision | the repo tip, or `source.revision` when set; flags at-risk source via poppy (`--dry-run`, `--no-poppy`) |
| `fleet` | machine toolchains | what poppy reports installed (`--json`). See [optional integrations](#optional-integrations) |
| `previews [--expired]` | preview lifecycle | declared expiry and automatic-reaping policy (`--json`) |

**Change something**

| Command | What it does |
|---|---|
| `join <p> <e> [svc]` | connect: ssh / render ssh / psql / redis-cli (`--dry-run`) |
| `run <p> <e> <svc> -- <cmd>` | run a one-off command on a box (`join`, non-interactive) |
| `deploy <p> <e> [svc]` | run the declared deploy (kamal/compose/render/script) and record it |
| `history [p] [e] [svc]` | deploys across the fleet from `poppy deploys`, plus this machine's log, newest first (`--since`, `--failed`, `-n`, `--local`, `--json`); `--recovery <id>` shows one deploy's [recovery timeline](#the-recovery-timeline) |
| `register …` | add/update a service (flag-driven, agent-friendly) |
| `import [provider] [--apply]` | adopt live provider resources into the registry as manifests; dry-run by default |
| `init <p> <e>` | scaffold + optionally provision the idealized stack |
| `reap <p> <e> [--execute]` | plan or execute cleanup for one expired preview |
| `reap --expired [--execute]` | plan or execute all expired `auto_reap` previews |

**Local development** — a separate concern from the prod-facing commands above,
namespaced accordingly. See [the development contract](#the-development-contract).

| Command | What it does |
|---|---|
| `dev <verb> [project]` | run a contract verb: `up`, `down`, `logs`, `status`, `url`, `test` |
| `dev list` / `dev check` / `dev contract` | what has a working copy, does it conform, what the verbs mean |
| `dev init [dir]` | scaffold the contract and the stack hint into a repository (`--dry-run`, `--register`) |
| `dev auth <action>` | the login cache for local dev apps: `get`, `add`, `worked`, `list`, `forget` |
| `verify [--full] [--status <owner/repo>@<sha>] [p [svc]]` | run a checkout's `make verify` against its own empty database, free ports and the dev manifest's secrets; `--status` records the result as a GitHub commit status (`houseparty help verify`) |
| `verify --sweep` | drop leftover verify databases older than 6 hours |

`dev.ports` in a dev manifest lists env vars besides `PORT` that `verify` gives
a free port. Older binaries reject a manifest with that field, so release and
pin the new houseparty everywhere before a manifest in the registry uses it.

Each deploy that reaches a box is appended to `~/.houseparty/deploys.jsonl`.
After a successful deploy, houseparty reads back the commit the service runs
(the same read as `provenance`, so the service needs a `source` with
`revision_from`) and stores it in the record. A compose service with a
`source.repo` and a `deploy.service` needs no `revision_from`: houseparty
inspects that service's container and takes its image's
`org.opencontainers.image.revision` label, or the image tag when the tag is a
commit (`abc1234` or `sha-abc1234`). When `poppy` is on `PATH` the
record is also handed to `poppy deploy-record`, which publishes it to the poppy
hub. That is how operations sees deploys run from every machine. houseparty
also posts `houseparty_deploy_timestamp_seconds` (when the deploy started) and
`houseparty_deploy_duration_seconds` to VictoriaMetrics, one sample per deploy
labeled by project, env, service and outcome, with a 2s timeout. The store is
`HOUSEPARTY_METRICS_URL`, or when that is unset the scheme and host of the
`health.http` of the registry service named `metrics`. Neither series is a
counter: count deploys with `count_over_time`, not `rate` or `increase`:

```promql
sum by (project, env, service) (count_over_time(houseparty_deploy_timestamp_seconds[7d]))
```

When a successful deploy has a revision and a GitHub `source.repo`, houseparty
also asks GitHub through `gh api` how far it is from the source branch. It
posts `houseparty_deploy_main_ahead_commits{project,env,service}`, the commits
on the branch the deploy does not ship. For the pull requests merged into the
branch whose merge commits this deploy ships and the previous recorded deploy
of the service did not, it posts a histogram of the wait from merge to the end
of the deploy, `houseparty_pr_merge_to_deploy_seconds{project,env}`, with
buckets of 5m, 1h, 6h, 1d, 3d and 7d. Each deploy's samples count only its own
pull requests, so sum them over the window first:

```promql
histogram_quantile(0.5, sum by (le) (sum_over_time(houseparty_pr_merge_to_deploy_seconds_bucket[30d])))
```

The first deploy of a service with a revision has nothing to compare against,
so it only posts the ahead count.

None of these steps can fail a deploy; each only warns.

After a successful prod deploy, houseparty sends one `SHIPPED` message through
the [notifier](#notifications) with the service's repo id, `project/env/service`
and the deployed revision. It names no recipient; Mailbox routes SHIPPED to
`role:chief-of-staff`. A service without a `source.repo` sends nothing. Like the
steps above, a failed send prints one warning line and never
fails the deploy.

Finally, `mcp` runs the MCP server for agents — see [Agents (MCP)](#agents-mcp).

Names resolve by exact match, then unambiguous prefix, then subsequence — so
`houseparty find ac pr` finds `acme/prod`.

`status`, `cost` and `tags` operate on a whole env and will tell you so rather
than quietly ignoring a service argument; `find` and `provenance` accept one.

### The deploy record

`houseparty history --json` prints the deploy records as a JSON array, newest
first, with each watch result folded into the deploy it belongs to
(`~/.houseparty/deploys.jsonl` holds the raw records, one per line). Tooling
that traces a problem back to the change that caused it reads these fields
([internal/history/history.go](internal/history/history.go)); commits are full
SHAs, shortened here:

```json
{
  "id": "9f2c1d7a0b3e4f51",
  "time": "2026-12-23T10:00:00Z",
  "project": "acme", "env": "prod", "service": "web",
  "ok": true,
  "repo": "git@github.com:example-org/acme.git", "branch": "main",
  "revision": "c3c3c3c",
  "previous_revision": "a1a1a1a",
  "commits": ["b2b2b2b", "c1c1c1c", "c3c3c3c"],
  "rolled_back": true,
  "rolled_back_to": "a1a1a1a",
  "rolled_back_at": "2026-12-23T10:04:12Z",
  "health_check": true
}
```

| Field | Meaning |
|---|---|
| `id` | the deploy id |
| `time` | when the deploy started (UTC) |
| `ok` | whether the deploy itself succeeded |
| `revision` | the commit the service runs after a successful deploy |
| `previous_revision` | the revision of the service's last successful deploy before this one that was not rolled back; left out for a first deploy and for a deploy that failed, including one rolled back at deploy time |
| `commits` | the commits this deploy ships that `previous_revision` did not, oldest first, from GitHub's compare; left out when `previous_revision` is, and for a source not on GitHub |
| `rolled_back`, `rolled_back_to`, `rolled_back_at` | the deploy was replaced by what ran before, with that revision, image id or `svc=sha256:...,...` list of image ids, at that time; set by a rollback at deploy time or by its watch, and left out otherwise |
| `health_check` | whether the service declared a `health` check (`http`, `tcp` or `cmd`) when deployed; always present, `false` when it had none |

### The recovery timeline

`houseparty history <project> <env> <service> --recovery <deploy-id>` shows
what happened after one exact deploy. It reads the deploy, its watch and
rollback, the deploy before it and the later ones from the same history as
above. It reads the issue and PR that Mailbox links to the deploy's
`work_ref` and `pr_url` (`GET /v1/work` with `MAILBOX_TOKEN`). It also reads
the Operator evidence in a report saved with `python3 -m ops.execution_report
--action-id <id>` and passed as `--operator <file>`.

Each event has a time, source, event, outcome and evidence reference.
Service restoration and permanent repair are shown apart. The service is
restored when its watch ends `rolled_back` or a verified Operator playbook
restores it. An observation never restores it. A rollback at deploy time
leaves restoration `unknown`, because the record does not say whether the old
revision was healthy. The fix is the later deploy the Operator names.
Otherwise it is the latest later deploy that carries a linked issue or PR and
whose watch passed. The repair is verified once that deploy's watch passes. A source
that could not be read is listed as unavailable. `--json` prints the same
timeline ([internal/history/recovery.go](internal/history/recovery.go)).

## The idealized stack (`init`)

`init` renders a stack template (`stacks/`, default `standard-web`: Docker +
Caddy + Postgres + Redis behind Tailscale, firewalled to Tailscale-only except
80/443) into three artifacts:

1. a **docker-compose file** describing what actually runs on the box — its own
   reviewable, diffable file, not a heredoc buried in a shell script;
2. a **cloud-init bootstrap** script (installs Docker + Tailscale with the right
   tags, installs that same compose file, brings the stack up), and
3. a **registry manifest** so the box is find-able and join-able the moment it
   boots. Compose-managed services carry `deploy: {method: compose, service: …}`,
   so `houseparty deploy acme prod db` pulls and recreates just that container.

Caddy takes 80/443 on every interface; **Postgres and Redis bind to the box's
tailnet address**, so `psql` or a GUI client connects straight over Tailscale
with no tunnel, while nothing on the public internet can reach them. The bind
address is read once at boot (`tailscale ip -4`) into a compose `.env`, and the
bootstrap aborts rather than continue if it comes back empty — an empty bind
address would publish the databases on every interface.

### Postgres backups

The `standard-web` bootstrap installs a systemd timer, `<project>-pg-backup.timer`,
that runs `docker compose exec -T db pg_dump -Fc` daily (03:15 UTC, catching up
after downtime) into `/srv/<project>/backups/<db>-<timestamp>.dump` — files 0600,
directory 0700 — and deletes dumps older than 14 days, matching the db
service's `backups:` policy. Each run logs to the journal:

```sh
houseparty run acme prod web -- journalctl -u acme-pg-backup -n 20
houseparty run acme prod web -- sudo systemctl start acme-pg-backup   # back up now
```

**Backups are on the box only.** There is no offsite copy, so losing the box
loses them; copy dumps off if that matters. To restore one (this replaces the
objects in the database it restores):

```sh
houseparty run acme prod web -- sh -c 'cd /srv/acme && docker compose exec -T db \
    pg_restore -U acme -d acme_prod --clean --if-exists < backups/acme_prod-<timestamp>.dump'
```

`init` also writes the installer on its own as `<project>-<env>-backup.sh`. It
is idempotent, so a box provisioned before backups existed gets them with:

```sh
houseparty init acme prod     # re-renders the artifacts; leaves an existing manifest alone
houseparty run acme prod web -- sudo bash -s < .houseparty/init/acme-prod-backup.sh
```

```sh
houseparty init acme staging --dry-run
houseparty init acme staging
```

The first command previews the files. The second writes them locally.
The bootstrap is owner-only on Unix and reads `TS_AUTHKEY` on the target
when run manually. Keep any scripts generated by older versions private
and check them for embedded credentials before sharing.

To preview server creation, choose a provider below. Removing `--dry-run`
creates infrastructure and can incur charges.

```sh
houseparty init acme prod --provision hetzner --dry-run \
    --server-type cx22 --location nbg1
houseparty init acme prod --provision vultr --dry-run \
    --server-type vc2-1c-2gb --location ewr
houseparty init acme prod --provision proxmox --dry-run \
    --template ubuntu-service --server-type 2c-4g
```

On hetzner and vultr, `--provision` takes the provider key from
`HETZNER_TOKEN` / `VULTR_API_KEY`, then Vault
(`vault://secret/infra/hetzner#api_key`, `vault://secret/infra/vultr#api_key`).
The Clawband gateway is only used for reading inventory. Only provisioning reads
Vault for a key; `status`, `cost` and reconcile do not. A dry run reads neither.

With `--provision` and a `--class` (dev by default for the `devbox` stack),
init declares the new box in the manifest's `machines:` list with the id the
provider returned, and points the stack's services at it with `machine:`. An
existing manifest is not overwritten: the machine, and a `role: machine` service
named after the host, are appended as text, so comments and layout stay. That
is how several identical boxes share one manifest:

```sh
houseparty init workers dev --stack devbox --provision proxmox \
    --template ubuntu-dev --host build-dev
```

For the devbox stack, start with an Ubuntu template that has Tailscale
installed and a non-root cloud-init user. The bootstrap joins the tailnet,
enables SSH and configures persistent user services. Supply your own stack
override for additional trust roots, dotfiles or development tools.

init refuses a host that any manifest already declares, before it builds
anything. `--dry-run` prints the manifest it would write and writes nothing.

Secrets stay off the box's compose file: anything the template leaves as
`${VAR}` is interpolated by compose from `/srv/<project>/.env`, which the
bootstrap generates on first boot (the Postgres password is never in the
registry, the template, or the rendered artifacts).

Customize the stack by dropping `stacks/standard-web.yaml` (see
`stacks/standard-web.yaml.example`).

### Proxmox, and why its bootstrap arrives over SSH

Hetzner and Vultr take the bootstrap as cloud-init user-data on the create call.
Proxmox cannot: arbitrary user-data lives in a snippet file on the hypervisor's
own filesystem (`cicustom`), and no API endpoint writes one — `upload` accepts
`iso`, `vztmpl` and `import`, and nothing else. Writing that snippet means shell
access to the hypervisor.

Taking the SSH path instead is also the better of the two designs, because **the
bootstrap carries the Tailscale auth key**. A snippet is a plaintext file that
stays in `/var/lib/vz/snippets` after the box is built, readable by anything with
host access, for as long as nobody remembers to delete it. Piping the same script
over SSH puts the key on the one machine that needs it and leaves no copy behind.

So `--provision proxmox` clones a template, hands cloud-init only the things it
is good at (a user, an SSH key, a DHCP lease), boots the guest, waits for the
QEMU guest agent to report an address, waits for cloud-init to finish its first
boot (up to 20 minutes), and runs the bootstrap over SSH. If that SSH session is
lost partway, as it is when the guest changes its SSH configuration, the
bootstrap runs again over the tailnet name. Bootstraps are written to be run
more than once.

| Flag | Default | Notes |
|---|---|---|
| `--template REF` | `$HOUSEPARTY_PVE_TEMPLATE` | name or vmid; the error lists what exists |
| `--server-type` | `2c-4g` | `<cores>c-<memory>g[-<disk GB>]`; Proxmox has no plan catalogue |
| `--location` | `$PVE_NODE` | the node |
| `--ssh-key PATH` | `~/.ssh/id_ed25519.pub`, then `id_rsa.pub` | a `.pub` path or the key itself |
| `--ssh-user` | `root` | the cloud-init user; a non-root one runs the bootstrap under `sudo -n` |
| `--full-clone` | off | independent copy; the default linked clone is instant but pins the template |
| `--no-bootstrap` | off | create and boot only, and print the command to finish it yourself |

With `--no-bootstrap`, Houseparty skips key generation. When you're ready
to finish setup, set `TS_AUTHKEY` in your local shell and run the printed
command. It sends the key and the script over SSH through standard input.

Two requirements on the template: **qemu-guest-agent** must be installed and
enabled, because a DHCP guest's address is only knowable by asking the agent, and
the template should be a plain server image. A `cicustom` vendor snippet on the
template is dropped on the clone — otherwise a template that provisions developer
workstations would build a second dev box wearing a service's name.

For automatic provisioning, `--ts-authkey` takes precedence over
`TS_AUTHKEY`. Prefer the environment variable to keep credentials out of
command arguments. With neither set, Houseparty mints a single-use key
for the server's tags that expires in an hour. It uses the
Tailscale OAuth client at `$HOUSEPARTY_TS_OAUTH` (default
`vault://secret/infra/tailscale`, fields `client_id` and
`client_secret`). Only the bootstrap sent for provisioning receives the key.
The local script keeps `${TS_AUTHKEY:-}`. The client may only mint tags
that the tailnet policy lets it own, and a `devbox` joins with `tag:dev-vm` only.

Set `PVE_URL`, `PVE_TOKEN_ID`, `PVE_NODE` and `PVE_FINGERPRINT`.
Read the token from `PVE_TOKEN_SECRET` or the `houseparty-proxmox` keychain
item on macOS.

`PVE_FINGERPRINT` is the node's `ssl_fingerprint` from `/nodes`. It is strongly
recommended and checked strictly: Proxmox ships a self-signed certificate, so
pinning the leaf is what authenticates the server, and a malformed value is an
error rather than a silent downgrade to an unverified connection.

## Provider credentials, or none at all

Inventory reads use `HETZNER_TOKEN`, `VULTR_API_KEY` and `RENDER_API_KEY`.
Use read-only credentials for discovery wherever the provider supports them.
Provisioning requires separate write permissions.

The alternative is to read inventory through a Clawband
execution gateway, so **houseparty holds no provider credential**. Clawband keeps
the key encrypted and enforces a per-key tool allowlist, which is how a Vultr
credential becomes effectively read-only: a key permitted only
`vultr.list_instances` cannot delete an instance.

```sh
export CLAWBAND_URL=https://clawband.your-tailnet.ts.net
export CLAWBAND_TOKEN=...                 # a Clawband key, not a provider key
```

That is the whole configuration. Nothing is declared per provider: the key's
grants already say which accounts it may reach, so houseparty calls `tools/list`
and asks. Grant it `vultr.list_instances` and Vultr arrives through the gateway;
grant nothing else and the other providers fall back to their direct tokens if
present, so a gateway outage degrades one provider rather than blinding the tool.

Asking rather than being told also means a key holding **two accounts for the
same provider** is read from both. Naming one account in config would have
silently halved the inventory — and a half inventory reads as "these resources
do not exist" rather than "I did not look".

A provider that is neither configured nor tokened is *skipped*, and skipped is
not the same as empty — `status` will not report a service as deleted just
because its provider was never queried. Nor is *failed*: a provider that errored
has an unknown inventory, not an empty one.

### AWS

AWS reads EC2 and RDS by shelling out to the `aws` CLI. Every other provider is
a plain HTTP call, but AWS signs with SigV4 and resolves credentials through a
chain covering SSO, MFA, assumed roles and profile files — reimplementing that
means hand-rolling security-sensitive crypto or taking on `aws-sdk-go-v2`, which
would multiply a dependency list that is currently one item. Shelling out to the
real tool is what houseparty already does with `tailscale`, `ssh`, `psql`,
`kamal` and `op`, and it means SSO profiles work as soon as you `aws sso login`.

It is **opt-in**, unlike the token providers: AWS credentials usually already
sit on a developer machine, so activating whenever the CLI exists would make
every run reach into whatever account happened to be configured.

```sh
export HOUSEPARTY_AWS_PROFILES=sandbox,staging   # profiles from ~/.aws
export HOUSEPARTY_AWS_REGIONS=us-east-1,us-west-2
```

It is also the only multi-account, multi-region provider, so the sweep is a
profile × region matrix. Terminated instances are skipped (they linger in the
API for about an hour), EC2 names come from the `Name` tag since EC2 has no name
field, and RDS is best-effort so an account without RDS permission still reports
its EC2 fleet.

## Optional integrations

houseparty works without any of these. Each one stays off, with no network
call and no error, until it is configured.

| Integration | Turned on by | What it adds | Code |
|---|---|---|---|
| Clawband | `CLAWBAND_URL` and `CLAWBAND_TOKEN` both set | provider inventory read through the gateway instead of direct tokens (see [above](#provider-credentials-or-none-at-all)) | [internal/providers/clawband.go](internal/providers/clawband.go) |
| poppy | `poppy` on `PATH` | at-risk source in `provenance`, other machines' deploys in `history`, installed versions in `fleet`, the `brief` digest, and each deploy handed to `poppy deploy-record` | [internal/poppybridge](internal/poppybridge) |
| workplace-protocols (toolbox) | a `workplace-protocols.yaml` at `HOUSEPARTY_WORKPLACE_PROTOCOLS`, beside the registry, in `~/.dev-config/` or in `~/.houseparty/` | the toolchain contract that `fleet` and `brief` check machines against | [internal/workplaceprotocols](internal/workplaceprotocols) |

Without them, `fleet` and the `houseparty_fleet` MCP tool report that they
are not configured, and `workplace-protocols` without `--file` needs the
`tailscale` CLI to discover a manifest. `brief` still composes a digest; it
says poppy could not be reached.

## Agents (MCP)

houseparty is also an MCP server, so agents operate infra through typed tools:

```sh
claude mcp add houseparty -- houseparty mcp
```

Every tool is named `houseparty_<family>_<operation>`, and every description
opens with the class of the call, so an agent knows what a tool will do before
it makes it:

- **`[read]`** — observes; changes nothing, anywhere.
- **`[plan]`** — returns a command for the caller to run; changes nothing itself.
- **`[act]`** — changes something: a manifest, a running process, a stored file.

| Tool | Class | What it does |
|---|---|---|
| `houseparty_ls` | read | projects/envs/services |
| `houseparty_find` | read | full details for an env or service |
| `houseparty_status` | read | drift vs Tailscale + provider inventory, with observations and check gaps for machines, services and jobs |
| `houseparty_cost` | read | monthly estimate + orphans |
| `houseparty_fleet` | read | toolchain drift per machine |
| `houseparty_previews` | read | preview expiry and reaping policy |
| `houseparty_join` | plan | the connect command, secrets redacted |
| `houseparty_deploy` | plan | the deploy command(s) |
| `houseparty_provenance` | plan | how the running revision would be read |
| `houseparty_reap` | plan | exact cleanup commands for expired previews |
| `houseparty_register` | act | writes a service manifest |
| `houseparty_dev_list` | read | projects with a local working copy |
| `houseparty_dev_check` | read | does a working copy conform to the contract |
| `houseparty_dev_run` | act | run a contract verb (`up`/`down`/`logs`/`status`/`url`/`test`) |
| `houseparty_auth_get` | read | a stored dev login |
| `houseparty_auth_add` | act | record a dev login |
| `houseparty_auth_worked` | act | confirm a dev login still works |

A verb enum appears only in `houseparty_dev_run`, where the six contract verbs
are one call parameterized by a string; operations with different arguments get
their own tool.

Only attach clients you trust with local development access. Join and
deploy return plans. Register writes manifests and `houseparty_dev_run`
executes commands from the selected working copy. `houseparty_auth_get`
returns stored development passwords and any TOTP seed. Use disposable
development accounts and restrict access to these tools.

Not exposed over MCP: `run`, `init`, `import`, `validate`, `tags`, `config` —
`init` and `import` because they provision and bulk-write, the rest because
their answers are already reachable through the tools above.

## Development

```sh
make lint      # gofmt + vet + tests
make race      # tests under the race detector
```

See [Contributing](CONTRIBUTING.md) for the full test suite.

## The development contract

Deploying was solved; *starting something on your laptop* was not. Half this
fleet had no entry point at all, and the half that did disagreed — some
repositories had `run`, some `dev`, some `sim`, and twenty had only `lint`. An
agent arriving at a project had to reverse-engineer how to start it every time.

`houseparty dev` fixes that with a contract rather than a runner:

```sh
houseparty dev contract          # what the verbs mean and must guarantee
houseparty dev list              # every project with a working copy
houseparty dev up acme       # start it — returns only when it is usable
houseparty dev url acme      # where it landed
houseparty dev logs acme     # bounded, non-following
houseparty dev down acme     # stop it, keeping the data
houseparty dev check acme    # does this repo conform (--run to exercise it)
```

The registry says **where the checkout is**. The repository's own Makefile says
**what starting means**. Nothing here knows whether a project is Compose, uv,
dotnet or Expo underneath, which is the point — no single runner starts a Unity
editor and a Postgres cluster, so Compose is one implementation of the contract
rather than the interface to it.

### The semantics are the load-bearing part

The verb names are the easy half. These are the requirements, and each one is
here because it is a failure that has actually happened:

- **`up` blocks until the project is serving**, not until containers exist. The
  most common agent failure by far is start, probe, connection refused, conclude
  the project is broken. `docker compose up --wait` does this, and `dev check`
  fails a Makefile that omits it.
- **`up` is idempotent.** Agents retry.
- **`logs` is bounded and does not follow.** An unbounded `logs` pulls a hundred
  thousand lines into an agent's context; a following one blocks forever.
- **`down` preserves data.** Wiping the database is a separate, explicitly named
  target, so tidying up can never destroy state.
- **`url` exists** because agents otherwise guess port 3000 and are wrong.
- **`verify` says whether a change is shippable**, with exit 0 meaning yes. It
  runs with no TTY, reads `DATABASE_URL` and `PORT` from the environment, and
  writes `.verify/summary.md` (one row per step) with the logs beside it.
  `verify-full` adds the slow suites and e2e, and is what CI runs.

`houseparty dev check` reads the Makefile for exactly these mistakes — a target
that exists but misbehaves is worse than a missing one, because it looks
conformant. `--run` goes further and exercises the contract for real: up, then
status with no grace period, then a second up, then down twice.

`--path .` checks any directory with no registry entry, which is what makes it
usable as a CI gate in repositories that have not been registered yet. There is
a workflow to copy in `internal/devkit/templates/conformance.yml`, and a
reference Makefile in `templates/compose.mk`.

### Starting a new project

```sh
houseparty dev init --dry-run          # what it would write, and why
houseparty dev init --register         # write it, and the registry entry
```

It generates the **contract** — the Makefile, the CI gate, the registry dev
block — plus `ARCHITECTURE_HINT.md` and `.claude/verify.json`, and never
application code. A template that
scaffolds a server with a router, an ORM and a logging setup is wrong within
months and then keeps emitting stale code that gets copied forward; an agent
writes a better and more current one in seconds. What an agent cannot infer is
the conventions, and those are exactly what this writes.

`.claude/verify.json` is the same contract pointed at the agent. Claude Code's
Stop hook refuses to end a turn that changed source files unless a command it
runs itself exits zero; this file names that command as `make test`, so the
Makefile stays the single place a repository declares how it is tested. It is
written disabled when no test command could be inferred — a repository that
blocks on every turn before it has any tests teaches you to switch the gate off,
and a gate you switched off protects nothing.

`ARCHITECTURE_HINT.md` is the second half of that. The Makefile fixes *how* a
repository is run; the hint fixes *what it is built out of* — language, router,
database, migrations, job queue, frontend framework, package manager, lint and
format config, CI shape, the wire format for errors and lists. It is the one
question every new repository re-answers from scratch, and answers differently,
which is how a fleet ends up with four ways to paginate and three lint configs
that disagree about semicolons.

It is **advice, not contract**: `dev check` never reads it, and a repository
that deletes it still conforms. The enforcement is social — a deviation is
expected to be written down in the file's `Deviations` section, so a later
reader can tell a decision from an accident. The template depends on how the project runs.

| shape | when | readiness comes from |
| --- | --- | --- |
| `compose` | everything in containers | `compose up --wait` |
| `process` | a binary plus a local dependency | a poll you write |
| `hybrid` | datastores in compose, server on the host for hot reload | a poll, for the server |

The shape is inferred — a compose file with no `build:` is a datastores-only
stack, which is `hybrid` rather than `compose` — and every guess is printed, so
a wrong one is obvious rather than silent. It ends by running the checker over
what it just wrote, because the whole justification is that it produces
conformant repositories and that should be demonstrated rather than asserted.

The generated workflow runs the contract check on pushes and pull requests.

## Logging in, without a back door

Agents need to be users of the apps they work on. The tempting answer is a
dev-only endpoint that mints a session, and it is wrong twice over: it puts
auth-bypass code in production repositories, and it means the login flow — the
most security-critical path in the app — is the one path never exercised.

So there is no bypass. The agent signs up and logs in through the app's own
forms, exactly as a person does, and `houseparty auth` remembers what it used:

```sh
houseparty dev auth get acme      # least-privileged seat by default
houseparty dev auth add acme agent@dev.local <password> --role member
houseparty dev auth worked acme agent@dev.local
houseparty dev auth list
```

**It is a cache, not a source of truth.** The account lives in a local database,
so `make nuke` deletes it and leaves the entry behind. `get` therefore reports
how long since the credential last worked, and the loop is self-healing:

```
get → try to log in → on failure: sign up through the app, add, retry
```

Nothing needs seeding, so no repository grows schema-aware fixture code that
rots at the next migration. A fresh machine simply registers again.

`get` returns the **least privileged** stored seat unless a role is named, since
an agent handed owner rights for a task that needed none will eventually delete
something.

### Where this does not reach

Apps that only sign in with OAuth have no
password to store and no signup form to drive. Three options, in the order worth
trying: point the app at a local IdP in its dev stack (a config change, no app
code), use a real test account at the provider, or have agents work at the API
layer with a token. The registry records the gap rather than letting `auth get`
fail mysteriously.

## MCP

All of the above is exposed over MCP — `houseparty_dev_run`, `houseparty_dev_list`,
`houseparty_dev_check`, `houseparty_auth_get/add/worked` — so an agent gets typed
tools with schemas rather than a command vocabulary to memorise and write shell
for. That is deliberate: the goal is fewer things an agent has to invent, not a
cleverer CLI.
