# houseparty

Manage services across providers from one Git-backed registry. Houseparty is a
Go CLI and a local MCP server. It reads YAML manifests, compares them with
Tailscale and cloud inventory, and builds connection and deployment commands.

```sh
houseparty find acme prod          # what is acme/prod? hosts, services, secrets (as pointers)
houseparty join acme prod          # ssh into the primary box
houseparty join acme prod db       # psql into the managed database
houseparty status                     # diff the registry against live Tailscale + providers
houseparty init acme staging       # scaffold the idealized stack for a new env
```

The registry is the **single source of truth** (versioned, reviewable,
diffable). Tailscale is the **network substrate** (MagicDNS names, ACL tags,
keyless SSH). Live systems are *reconciled against* the registry — never the
other way around.

---

## Why this exists

Deploying fast across four providers means four different setups and no single
place that knows what exists. houseparty is the semantic index on top:

- **Tailscale** already gives you the network, stable names, identity, and SSH.
- **The registry** adds the meaning Tailscale can't: "acme-prod's Postgres is
  a Render managed instance, connection string at `render-env://…`, deployed by
  compose on the box, owned by project X."
- **The CLI/MCP** turns that into one-liners and typed agent tools.

## Install

```sh
make build         # -> bin/houseparty
make install       # -> $GOBIN/houseparty
```

Requires Go 1.26+. The only dependency is `gopkg.in/yaml.v3`.

## Quick start

```sh
# Point at a registry (a directory of manifests kept in git).
export HOUSEPARTY_REGISTRY=./examples/registry

houseparty ls
houseparty find acme prod
houseparty join acme prod --dry-run     # preview the exact command
houseparty status acme prod             # reconcile against reality
```

Config precedence is flags > env > `~/.houseparty/config.yaml` > defaults. Run
`houseparty config` to see what's resolved, `houseparty config init` to write a
starter file.

## The registry

One YAML file per environment, at `<registry>/<project>/<env>.yaml`:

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
`op://…` (1Password), `render-env://SERVICE/VAR`, `env://VAR`, `file://path`.
This keeps the registry safe to commit and safe to hand an agent.

## Commands

| Command | What it does |
|---|---|
| `ls [project]` | list projects/envs/services |
| `find <p> <e> [svc]` | full details for an env or service (`--json` supported) |
| `join <p> <e> [svc]` | connect: ssh / render ssh / psql / redis-cli (`--dry-run`) |
| `run <p> <e> <svc> -- <cmd>` | run a one-off command on a box |
| `status [p] [e]` | reconcile registry vs Tailscale + providers |
| `cost [p] [e]` | estimate monthly spend by project; flag orphan resources (`--orphans`) |
| `provenance <p> <e> [svc]` | compare the running revision against the repo tip; flag at-risk source via poppy (`--dry-run`, `--no-poppy`) |
| `fleet` | reconcile the fabric toolchain contract against what machines report installed via poppy; flag per-machine drift (`--json`). |
| `register …` | add/update a service (flag-driven, agent-friendly) |
| `deploy <p> <e> [svc]` | run the declared deploy (compose/render/script) |
| `init <p> <e>` | scaffold + optionally provision the idealized stack |
| `tags [p] [e]` | derive per-host Tailscale tags + an ACL snippet |
| `validate` | parse+validate every manifest (use in CI) |
| `config [init]` | show/scaffold configuration |
| `mcp` | run the MCP server for agents |

Names resolve by exact match, then unambiguous prefix, then subsequence — so
`houseparty find ac pr` finds `acme/prod`.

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

```sh
houseparty init acme staging                        # offline: writes compose + script + manifest
houseparty init acme prod --provision hetzner \     # actually creates the box
    --server-type cx22 --location nbg1 --ts-authkey $TS_AUTHKEY
houseparty init acme prod --provision vultr \       # …or on Vultr
    --server-type vc2-1c-2gb --location ewr --ts-authkey $TS_AUTHKEY
```

Secrets stay off the box's compose file: anything the template leaves as
`${VAR}` is interpolated by compose from `/srv/<project>/.env`, which the
bootstrap generates on first boot (the Postgres password is never in the
registry, the template, or the rendered artifacts).

Customize the stack by dropping `stacks/standard-web.yaml` (see
`stacks/standard-web.yaml.example`).

## Agents (MCP)

houseparty is also an MCP server, so agents operate infra through typed tools:

```sh
claude mcp add houseparty -- houseparty mcp
```

Tools: `houseparty_ls`, `houseparty_find`, `houseparty_status`,
`houseparty_cost`, `houseparty_provenance`, `houseparty_register`,
`houseparty_join_command`, `houseparty_deploy_plan`.

Only attach clients you trust with local development access. Join and
deploy return plans. Register writes manifests with secret references.

## Development

```sh
make lint      # gofmt + vet + tests
make race      # tests under the race detector
```