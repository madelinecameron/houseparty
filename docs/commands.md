# Command reference

Run `houseparty help` for the installed command list, or
`houseparty help deploy` for one command. The usual order is
`houseparty [global flags] command project environment service`.
In the tables, brackets mark optional arguments. Use full names in scripts.

| Common flag | Purpose |
| --- | --- |
| `--registry PATH` | Select the directory that contains project directories |
| `--json` | Request machine-readable output for commands that support it |
| `--no-color` | Disable ANSI color |
| `--version` | Print the installed version |
| `--dry-run` | Preview supported operations. Check each command's effects below. |

## Look up a service

| Command | What it does |
| --- | --- |
| `ls [project]` | List projects, environments, machines and services |
| `find PROJECT ENV [SERVICE]` | Show the registered addresses and configuration |
| `validate` | Check the registry structure and references |
| `tags [PROJECT] [ENV]` | Derive Tailscale tags and an ACL snippet |
| `config` | Show resolved configuration paths |

Use [registry configuration](registry.md) for lookup problems.
`find` accepts unambiguous abbreviations. If a match surprises you,
repeat the command with full names.

## Check live systems

| Command | What it does |
| --- | --- |
| `status [PROJECT] [ENV]` | Report drift, observations and gaps in live inventory |
| `cost [PROJECT] [ENV]` | Estimate spend. Use `--orphans` to list untracked resources. |
| `provenance [PROJECT] [ENV] [SERVICE]` | Compare the running revision with Git. `--dry-run` prints the plan. |
| `history [PROJECT] [ENV] [SERVICE]` | Read deployment records. Use `--local` to limit results to this machine. |
| `previews [--expired]` | Read expiry and automatic cleanup policy from manifests |

See [live inventory](inventory.md) for credentials and
[deployment history](history.md) for recovery timelines.

## Connect and deploy

| Command | Effect |
| --- | --- |
| `join PROJECT ENV [SERVICE]` | Open SSH or a database client. `--dry-run` previews the connection. |
| `run PROJECT ENV SERVICE -- COMMAND` | Execute a command remotely without opening an interactive shell |
| `deploy PROJECT ENV [SERVICE]` | Run a deployment. Without a service, target all deployable services in that environment. Preview with `--dry-run`. |
| `restart-service` | Restart a qualifying failed or unhealthy service |
| `restore-service` | Recover the previous version after a failed automatic rollback |
| `deploy-service` | Deploy against an expected revision and record a receipt |

See [deployments](deployments.md) for health checks and
[guarded recovery](recovery.md) for the required IDs and checks.

## Change configuration or infrastructure

| Command | When it writes |
| --- | --- |
| `config init` | Creates a local configuration file |
| `register [flags]` | Adds or updates a service manifest |
| `import [PROVIDER]` | Previews imported resources. `--apply` writes manifests. |
| `init PROJECT ENV` | Writes local files and a manifest. Use `--dry-run` to preview without writing. Adding `--provision` can create a server. |
| `reap PROJECT ENV` or `reap --expired` | Prints a plan. `--execute` runs cleanup and removes successful targets' manifests. |

Read [provisioning](provisioning.md) and [preview cleanup](registry.md#retire-a-preview-environment)
before operating on live resources.

## Local projects and integrations

| Command | What it does |
| --- | --- |
| `dev` | Run project Makefile targets, check conventions, generate files or manage development logins |
| `verify` | Test a registered checkout with temporary database and port allocation |
| `mcp` | Start the local MCP server over standard input and output |
| `fleet` | Compare reported tool versions with the expected versions |
| `brief` | Send an operations digest. `--dry-run` previews it without sending. |
| `workplace-protocols` | Discover configuration over Tailscale or read `--file PATH`. `--write` saves local settings. |

`fleet` needs a [toolchain manifest](../internal/workplaceprotocols)
and installed versions from [Poppy](../internal/poppybridge). These
integrations are optional for the basic registry and deployment workflow.

[Local development](development.md) · [MCP permissions](mcp.md) · [Houseparty overview](../README.md)
