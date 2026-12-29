# Check what is running

Start with `find` to see what the registry says. Then choose a live check
based on the question you need to answer.

| Question | Command | Evidence |
| --- | --- | --- |
| Where should Acme be running? | `houseparty find acme prod` | Local manifest |
| Is a machine missing or untracked? | `houseparty status acme prod` | Tailscale nodes, available provider inventory and observations |
| Are we paying for an untracked resource? | `houseparty cost --orphans` | Provider inventory and available pricing |
| Is the running version current? | `houseparty provenance acme prod web` | Running revision and a source branch or pinned commit |
| What did the last deployment do? | `houseparty history acme prod web --local` | Local deployment records |

These commands report findings. Decide how to resolve a discrepancy
before editing the registry or changing a server.

## Connect only the sources you need

The bundled examples, `ls`, `find` and `validate` work without provider
access. Use read-only access for discovery wherever possible. Live
inventory and provisioning have different permission requirements.

| Source | How to enable inventory |
| --- | --- |
| Tailscale | Sign in to the Tailscale CLI on the machine running Houseparty. |
| Hetzner | Supply `HETZNER_TOKEN`. |
| Vultr | Supply `VULTR_API_KEY`. |
| Render | Supply `RENDER_API_KEY`. |
| AWS | Configure the AWS CLI, then explicitly select profiles and regions below. |
| Proxmox | Configure the [node and API credentials](provisioning.md#proxmox). |

For AWS the CLI checks each selected profile and region combination.
EC2 uses the `Name` tag and skips terminated instances. RDS discovery
is best effort, so a successful EC2 listing can coexist with missing
RDS permissions.

```sh
export HOUSEPARTY_AWS_PROFILES=sandbox,staging
export HOUSEPARTY_AWS_REGIONS=us-east-1,us-west-2
```

An optional [Clawband gateway](../internal/providers/clawband.go) can
supply inventory for supported accounts. Set both `CLAWBAND_URL` and
`CLAWBAND_TOKEN`. Houseparty discovers allowed operations and accounts.
It can fall back to direct provider tokens when a provider is unavailable
through the gateway. Omit those tokens if you require gateway-only access.

## Interpret gaps before acting

A skipped or failed provider leaves its inventory **unknown**. Check
credentials and the reported gaps before concluding a host disappeared.
Project filters narrow the report. The live inventory sweep can still
query all configured sources, and untracked resources are identified
against the whole registry.

`status` includes lifecycle state and available observations for machines,
services and jobs. A missing observation can mean missing telemetry.
`cost` uses provider prices or a bundled price list and lists unpriced
resources separately. Check currencies and provider invoices before
using estimates for budgeting.

## Compare a deployed revision with Git

Add this fragment to the web service in the [registry example](registry.md#put-the-app-and-its-database-together).

```yaml
source:
  repo: https://github.com/example-org/acme.git
  branch: main
```

Run `houseparty provenance acme prod web --dry-run` to preview how
Houseparty would read the revision. A Compose service with `deploy.service`
can use the image's `org.opencontainers.image.revision` label or a commit
tag such as `sha-abc1234`. Set `source.revision_from` explicitly for
`image-label`, `render-api` or a `file` containing the revision. Use a
full commit ID in `source.revision` to compare against a pin.

A live check can use SSH, the Render API and `git ls-remote`. If Poppy is
installed it can also flag work present on just one machine. Pass
`--no-poppy` to skip that check.

## Import an existing inventory

`houseparty import hetzner` previews a set of manifests. It groups
resources named like `acme-prod-web` by project, environment and service.
The default environment names are `dev`, `staging`, `prod` and `internal`.
Change `environments` in the configuration if yours differ. Check skipped
names and the proposed grouping. Adding `--apply` writes manifests locally.
Review the diff and run `houseparty validate` before committing.

[Registry guide](registry.md) · [Deployment history](history.md) · [Provider implementation](../internal/providers)
