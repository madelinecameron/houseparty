# Should I use Houseparty?

Pick two services owned by different people. Can someone on call find
the running revision, open a shell, and check the last deployment for
both without asking either owner for instructions?

If the answer is yes, another registry may add work for little benefit.
If each service has its own runbook, Houseparty gives the team a common
set of commands while each project keeps its own deployment process.

## Why not just use `make deploy`?

For a single app, a Make target can be all you need. The difference
shows up when the app moves. A deploy script might know its new host,
while the command in the on-call guide still points to the old one.

With Houseparty, `find`, `join`, and `deploy` read the same service entry.
Change the host in that entry and all three commands pick it up on the
next pull. [Try changing a hostname](first-service.md#3-check-the-plan)
and compare both previews. If a script already handles a complex release,
you can [call it from the registry](deployments.md#choose-a-method).

## What you can keep

- **Your Compose files.** [Compose already supports production deployments](https://docs.docker.com/compose/how-tos/production/).
  Houseparty records which server, directory and Compose service go
  together for a given application and environment.
- **Your rollout tool.** Kamal already provides [container inspection and remote commands](https://kamal-deploy.org/docs/commands/app/)
  and [rollback](https://kamal-deploy.org/docs/commands/rollback/).
  If all your apps use Kamal, that may cover what you need. For a mixed
  setup, Houseparty can catalog those apps alongside other services.
  Keep Kamal responsible for its own rollouts.
- **Your automation.** [Ansible playbooks](https://docs.ansible.com/projects/ansible/latest/playbook_guide/playbooks_intro.html)
  can cover many of the same tasks. Houseparty supplies a specific
  service model, revision checks and deployment records. If your
  inventory and playbooks already provide that workflow, weigh the cost
  of keeping two inventories in sync.

## Which tool would I reach for first?

| My main job | Start with | Where Houseparty fits |
| --- | --- | --- |
| Run a group of containers defined together | [Docker Compose](https://docs.docker.com/compose/) | Keep the Compose file. Houseparty records which host, directory and service to target in each environment. |
| Roll out a containerized web app across servers with traffic switching | [Kamal](https://kamal-deploy.org/) | Keep Kamal in charge of the rollout. Houseparty can still catalog the app and its database. There is no built-in `kamal` deploy method. |
| Configure machines or automate multi-step operations across hosts | [Ansible](https://docs.ansible.com/projects/ansible/latest/getting_started/basic_concepts.html) | Keep playbooks for host configuration. Use Houseparty if you also need a common service inventory and release history. |
| Give developers a platform for builds, apps, databases, domains and HTTPS | [Coolify](https://coolify.io/docs/core/what-is-coolify) | Houseparty suits a team that already operates those pieces and wants a local CLI to reach them. |
| Manage the lifecycle of networks, servers and other cloud resources | [Terraform](https://developer.hashicorp.com/terraform/intro) | Provision resources there and record their hostnames and provider IDs in Houseparty. Its `init` command also supports a few server templates. |
| Keep Kubernetes applications synchronized with Git | [Argo CD](https://argo-cd.readthedocs.io/en/stable/) | Houseparty reads a checkout when invoked. A registry commit alone triggers no deployment or reconciliation. |
| Find and operate services across existing hosts and managed providers | [Houseparty](../README.md) | Start with inventory and connection previews. Add deploy instructions only for services you want it to deploy. |

## What would I have to adopt?

- **A small registry.** One YAML file per environment. A private Git
  repository gives you review and history. The CLI reads local files.
- **Your existing access controls.** Operators need the relevant SSH
  permissions, provider credentials and local clients for live operations.
  A registry entry grants no access on its own.
- **An owner for each change.** Decide who updates the registry when a
  service moves. Inventory checks only cover the providers you connect.
  Keep one tool responsible for each deployment or provisioning action.

## Try it on one service

Pick a staging app that someone else usually deploys. Follow the
[first service guide](first-service.md) and ask whether you can identify
the host, the connection and the exact deployment target from the preview.
If that saves a trip to the runbook, add its database next.

[Back to Houseparty](../README.md) · [Command reference](commands.md)
