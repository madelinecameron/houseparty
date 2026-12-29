# Set up a new server

Use `init` when you want a server built from a template. For an existing
host, [describe the service directly](first-service.md).

**Preview first.** `houseparty init demo staging --dry-run` shows
planned files without writing them or contacting a provisioning API.
Omit `--dry-run` to generate the files locally. The bootstrap is
owner-only on Unix. For manual setup, supply `TS_AUTHKEY` on the
target machine when you run the script.

## Inspect the default stack

With the CLI installed, run this in a POSIX shell from a trusted directory.
The subshell limits the changes to your environment. The example writes
only to a new private directory, prints its location and creates no VM.

```sh
(
  set -eu
  unset TS_AUTHKEY
  preview=$(mktemp -d)
  mkdir "$preview/registry"
  houseparty --registry "$preview/registry" init demo staging --out "$preview/generated"
  houseparty --registry "$preview/registry" validate
  printf '%s\n' "$preview"
)
```

Inspect `registry/demo/staging.yaml` and the files in `generated/`.
The [standard-web template](../internal/stack/builtin/standard-web.yaml)
provides a Docker Compose project, bootstrap and Postgres backup installer.
The application service needs an image configured on the host. Check
`APP_IMAGE` and `SITE_ADDRESS` in the server's `.env` before deploying.

Caddy listens on ports 80 and 443. Postgres and Redis bind to the host's
Tailscale address. The bootstrap stops if it cannot determine that address.
Review network rules and the [stack overrides](../stacks/README.md)
before provisioning.

## Provision deliberately

**Adding `--provision` without `--dry-run` creates infrastructure and
can incur charges.** Check the account, location, server size, access
policy and bootstrap first. See `houseparty help init` for flags.

| Provider | Credentials | Bootstrap |
| --- | --- | --- |
| `hetzner` | `HETZNER_TOKEN` or the configured Vault fallback | Cloud-init user data |
| `vultr` | `VULTR_API_KEY` or the configured Vault fallback | Cloud-init user data |
| `proxmox` | Node-specific settings below | Clone a template, boot, then run over SSH |

The [provisioning code](../internal/cli/init.go) defines the Vault fallback
paths. A read-only inventory gateway cannot provision servers. For automatic
setup, `--ts-authkey` takes precedence over `TS_AUTHKEY`. Prefer the
environment variable to keep credentials out of command arguments.
With neither set, provisioning can mint a single-use key from the
OAuth client selected by `HOUSEPARTY_TS_OAUTH`. The client needs permission
for the requested tags. All three paths keep the local placeholder
intact. Only the provisioning payload receives the key.

`--class` records a machine and its provider ID after creation. The
`devbox` template defaults to the `dev` class. Use unique host names.
An existing manifest is normally preserved, and machine declarations
can be appended to it. Review the Git diff. `--force` permits replacement.

## Proxmox

Configure `PVE_URL`, `PVE_TOKEN_ID`, `PVE_NODE` and the verified node
certificate fingerprint in `PVE_FINGERPRINT`. Supply the token through
`PVE_TOKEN_SECRET` or the `houseparty-proxmox` keychain item on macOS.
Use a plain cloud-init template with the QEMU guest agent installed
and enabled. The bootstrap needs SSH access and root privileges or
passwordless `sudo` for the chosen user.

| Flag | Purpose |
| --- | --- |
| `--template` | Template name or VM ID, defaults to `HOUSEPARTY_PVE_TEMPLATE` |
| `--server-type` | Size such as `2c-4g` or `2c-4g-40` including disk size |
| `--location` | Override the node |
| `--ssh-key` and `--ssh-user` | Select a public key and cloud-init account |
| `--full-clone` | Create an independent copy. A linked clone depends on its template. |
| `--no-bootstrap` | Create and boot the guest, leaving setup to the operator |

With `--no-bootstrap`, Houseparty skips key generation and prints the
command to finish setup. When you're ready, set `TS_AUTHKEY` in your
local shell and run that command. It sends the key and the saved script
over SSH through standard input.

For automatic setup, Houseparty waits for the guest agent to report an address and for
cloud-init to finish. It sends the bootstrap over SSH so the hypervisor
does not need a persistent snippet containing a Tailscale key. If the
guest changes SSH configuration, setup can retry over the tailnet.
Make custom bootstraps safe to repeat.

## Postgres backups

The default stack installs a daily systemd timer at 03:15 UTC. It
creates custom-format dumps with `pg_dump -Fc` under
`/srv/<project>/backups` and removes dumps older than 14 days.
The directory is mode `0700` and dumps are mode `0600`.

**These backups live on the same server.** Arrange a separate copy and
test restoration into an isolated database before relying on them.
The backup installer can also be reviewed and applied separately to
an existing compatible host.

For an actual server built with this template, check the timer and logs.
Adapt the names to your registry.

```sh
houseparty run acme staging web -- systemctl status acme-pg-backup.timer
houseparty run acme staging web -- journalctl -u acme-pg-backup -n 20
```

Application rollback does not restore database contents. Check the target
database and backup before any restore that replaces objects.

[Stack templates](../stacks/README.md) · [Security](../SECURITY.md) · [Deployments](deployments.md)
