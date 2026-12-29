# Houseparty

**One deploy command for Docker Compose, Render, and your own release scripts.**

Houseparty is a CLI for teams whose services ship in different ways.
Give it a project, an environment, and a service name. It looks up the
host, directory, and deploy instructions in a shared Git repository.
The same three names let you open a shell, check which commit is live,
and see what happened during the last deployment.

With the [sample registry](examples/registry/globex/prod.yaml) selected,
you can preview two releases in the same project.

```sh
houseparty deploy globex prod api --dry-run
houseparty deploy globex prod web --dry-run
```

For `api`, Houseparty would connect over SSH, change to `/srv/globex`,
and update the `app` service with Docker Compose. For `web`, it would
ask Render to deploy `srv-globexweb`. Both previews show the commands
before you run them.

**If the API moves to Render, the team's deploy command stays the same.**
Change its YAML entry once. Everyone who pulls the registry gets the new
instructions, including the next person on call.

## Did the fix actually ship?

The fix merged this morning, CI passed, and the bug is still happening.
Use the same service name to check what actually reached production.

| Question | Command |
| --- | --- |
| Where does the API run? | `houseparty find globex prod api` |
| Which commit is live and how does it compare with Git? | `houseparty provenance globex prod api` |
| Did a deployment roll back? | `houseparty history globex prod api` |
| How do I get a shell? | `houseparty join globex prod api` |

The sample registry is for previews. Live revision checks need
[source information](docs/inventory.md#compare-a-deployed-revision-with-git)
and access to the running service. History starts with deployments
recorded on your machine. For Compose and files deployments, you can also
[watch health and roll back automatically](docs/deployments.md#what-rollback-can-restore).

## When is it worth adding?

Houseparty is useful when switching projects means learning a new
deployment process or asking someone for a hostname. Start with one
service. Run the CLI locally or in CI. There's no Houseparty server
to install.

The cost is keeping the registry current. `houseparty status` can flag
differences from live inventory, but someone still needs to review them.
If one platform already handles deployment, access and release history
for everything you run, there's little reason to add another layer.

[Compare Houseparty with Compose, Kamal, Ansible, Coolify, Terraform and Argo CD](docs/choosing-houseparty.md)

## Try it with fictional services

You need Git, Make and Go 1.26.12 or newer. The build downloads Go modules.
The demo needs no cloud account, Docker daemon or Tailscale connection.

```sh
git clone https://github.com/madelinecameron/houseparty.git
cd houseparty
make build
bin/houseparty --registry examples/registry validate
bin/houseparty --registry examples/registry find globex prod
bin/houseparty --registry examples/registry join globex prod api --dry-run
bin/houseparty --registry examples/registry join globex prod web --dry-run
bin/houseparty --registry examples/registry deploy globex prod api --dry-run
bin/houseparty --registry examples/registry deploy globex prod web --dry-run
```

Look for these rows in the `find` output.

```text
SERVICE  ROLE    PROVIDER  CONNECT        ADDRESS
api      app     vultr     tailscale-ssh  globex-prod-api
web      app     render    render-ssh     render:srv-globexweb
worker   worker  render    render-ssh     render:srv-globexworker
```

The `join` previews select `tailscale ssh` for the API and `render ssh`
for the web app. Compare the two deployment plans. The API plan includes
`docker compose pull app` and `docker compose up -d app` in `/srv/globex`.
The web plan prints `render deploys create srv-globexweb --wait --confirm`.
Neither preview executes the commands.

**Next, [add your first service](docs/first-service.md)** using plain SSH
and an existing Compose project.

## What else can I do?

| Question | Where to start |
| --- | --- |
| Would this help alongside Compose, Kamal or Coolify? | [Compare deployment tools](docs/choosing-houseparty.md) |
| How do I describe hosts, databases and secrets? | [Registry guide](docs/registry.md) |
| Does the running infrastructure match the registry? | [Inventory, costs and deployed revisions](docs/inventory.md) |
| How do I ship a change and check its health? | [Deployments and rollback](docs/deployments.md) |
| What changed before an incident? | [Deployment history](docs/history.md) and [recovery](docs/recovery.md) |
| Can I set up a new server? | [Provisioning and backups](docs/provisioning.md) |
| Can I use the same commands across local projects? | [Local development](docs/development.md) |
| Can an MCP client use Houseparty? | [MCP tools and permissions](docs/mcp.md) |

Keep your registry private. Review commands and file destinations before
running them. Store secret references in Git and protect generated files
on the target host. Read [Security](SECURITY.md) before granting access.

[Command reference](docs/commands.md) · [Contributing](CONTRIBUTING.md) · [MIT license](LICENSE)
