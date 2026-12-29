# Describe your services

A registry is a directory. Each file describes one environment of one
project. Keep it in a private Git repository so teammates can review
changes to hosts, access methods and deploy instructions together.

```text
registry/
  acme/
    dev.yaml
    staging.yaml
    prod.yaml
  globex/
    prod.yaml
```

Use lowercase letters, digits and hyphens for project, environment and
service names. Each service needs a unique name within its environment
and a `connect` method. The [loader](../internal/registry/load.go) skips
`ops/` at the root and `tests/` directories.

A [local development entry](development.md#adopt-the-development-commands)
can contain just a project, environment and `dev.path`. You can record
a checkout before it has a deployed service.

## Pick the registry

`houseparty --registry ./registry ls` selects a directory for one command.
Set `HOUSEPARTY_REGISTRY` to reuse it across commands, or run
`houseparty config init` and edit `registry_path` in
`~/.houseparty/config.yaml`. A flag takes priority over the environment,
then the configuration file, then built-in defaults. Check the effective
paths with `houseparty config`. `HOUSEPARTY_HOME` changes the directory
that holds the configuration and local history.

## Put the app and its database together

Save this as `acme/prod.yaml` in an empty registry. Run `houseparty validate`
against that registry before committing. The [bundled production example](../examples/registry/acme/prod.yaml)
also includes a Redis cache.

```yaml
project: acme
env: prod
services:
  - name: web
    role: app
    provider: hetzner
    provider_id: "90000001"
    connect: tailscale-ssh
    host: acme-prod-web
    deploy:
      method: compose
      path: /srv/acme
      service: app
  - name: db
    role: postgres
    provider: render
    provider_id: dpg-abc123
    connect: provider-api
    connection_secret: render-env://srv-acme/DATABASE_URL
```

`provider_id` matches the service to live inventory. `host` tells the
connection client where to go. The database ID identifies the database
while the secret reference points to the service that holds its URL.
The database has no `deploy` block, so deploying this environment skips it.

## Choose how to connect

| `connect` | What `join` uses | Provide |
| --- | --- | --- |
| `ssh` | SSH client | `host`, optionally `user` and `ssh_jump` |
| `tailscale-ssh` | `tailscale ssh` | Reachable tailnet host and appropriate access |
| `render-ssh` | `render ssh` | Render CLI access and service `provider_id` |
| `provider-api` | `psql` for Postgres or `redis-cli` for Redis | Database client, matching `role` and `connection_secret` |

`houseparty join acme prod db --dry-run` shows which client and secret
reference it would use. Use exact names for connections and deployments.
Without a service name, `join` selects the primary service only when
there is a unique first choice. Name the service to resolve a tie.

Keep one YAML document per manifest. Registration adds new services.
Registration requires a valid registry and uses `<project>/<env>.yaml`.
If an environment lives elsewhere, edit that file directly. To update
an existing service, edit its entry, review `git diff` and run
`houseparty validate`. If an interrupted registration leaves
`.<env>.yaml.lock`, confirm the writer has stopped before removing it.

## Keep credentials out of Git

Set ordinary configuration under `env`. Put references to secret values
under `secrets`. The following fragment belongs on a service.

```yaml
env:
  API_URL: https://api.example.com
  PORT: "8080"
secrets:
  DATABASE_URL: env://ACME_DATABASE_URL
  PAYMENT_KEY: vault://secret/acme/prod/payments#api_key
```

| Reference | Where Houseparty looks |
| --- | --- |
| `env://VAR` | Environment of the local process |
| `file://path` | A file accessible to the local process |
| `op://vault/item/field` | 1Password through the `op` CLI |
| `render-env://SERVICE/VAR` | Render service environment using `RENDER_API_KEY` |
| `vault://MOUNT/PATH#FIELD` | Vault KV v1 or v2 using `VAULT_ADDR` and `VAULT_TOKEN` or `~/.vault-token` |

Vault also honors `VAULT_NAMESPACE` and `VAULT_CACERT`. Validation checks
the [supported schemes](../internal/secrets), key names and common mistakes
such as password-bearing URLs. It cannot prove a reference resolves or
catch every secret. Use single-line strings for `env`, quote numbers and
booleans, and put each key in only one map. Treat `env` and `deploy.env`
as visible to users of the CLI and MCP.

During Compose and files deployments, Houseparty resolves references
locally and can write the values to `app.env` on the target with mode
`0600`. Protect the target and its backups. See [environment files](deployments.md#environment-files)
and the [security guidance](../SECURITY.md).

## Share one machine across services

Declare the machine once and reference it by name. A machine name is
unique across the registry. A service using `machine` inherits `provider`
and `provider_id`, so leave both fields off that service.

```yaml
project: acme
env: staging
machines:
  - name: acme-staging
    class: internal
    provider: hetzner
    provider_id: "90000002"
services:
  - name: api
    machine: acme-staging
    host: acme-staging
    connect: ssh
    role: app
  - name: worker
    machine: acme-staging
    host: acme-staging
    connect: ssh
    role: worker
    depends_on: [acme/staging/api]
```

- A manifest can describe machines without services. Machine classes
  include `production`, `internal`, `infra`, `ci`, `dev` and `home`.
- `depends_on` names existing services by `project/env/service`. A
  service's `checks` map names commands with a `cmd`, optional `user` and
  `timeout` of up to five minutes. Review each command before use.
- `status` defaults to `active`. Include a `status_reason` for a suspended
  or retired service. An RFC 3339 `until` on a suspension records the
  deadline. Update the manifest to lift the suspension.
- `jobs` describes scheduled work. Each selector must identify a unique
  job. `houseparty ls --json` includes machine, service and job status,
  along with log sources, checks and dependencies.

## Retire a preview environment

The [preview example](../examples/registry/acme/pr-123.yaml) declares
`lifecycle.kind: preview`, an expiry, `auto_reap` and the exact cleanup
argument list in `lifecycle.reap.argv`. Keep credentials out of those
arguments. The cleanup process inherits its environment.

```sh
houseparty previews --expired
houseparty reap --expired
```

These commands show candidates and a plan. **Adding `--execute` runs
cleanup and removes the manifest on success.** Bulk cleanup selects
expired previews with `auto_reap: true`. A named expired preview can be
cleaned up individually. Review the registry deletion in Git.
Run cleanup only from a reviewed registry, as a user with access limited
to the preview resources. Never run registry commands as root. If you
installed the example system timer from an earlier version, disable it
and review the service account and permissions before scheduling cleanup.

[First service](first-service.md) · [Live inventory](inventory.md) · [Commands](commands.md)
