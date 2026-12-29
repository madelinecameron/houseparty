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
| `--dry-run` | Preview a supported operation. Unsupported previews and conflicting execution flags fail before dispatch. |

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
| `history [PROJECT] [ENV] [SERVICE]` | Read this machine’s deployment records. |
| `previews [--expired]` | Read expiry and automatic cleanup policy from manifests |

See [live inventory](inventory.md) for credentials and
[deployment history](history.md) for watch and rollback results.

## Connect and deploy

| Command | Effect |
| --- | --- |
| `join PROJECT ENV [SERVICE]` | Open SSH or a database client. `--dry-run` previews the connection. |
| `run PROJECT ENV SERVICE -- COMMAND` | Execute a command remotely without opening an interactive shell |
| `deploy PROJECT ENV SERVICE` | Deploy one exact service. Replace `SERVICE` with `--all` for every deployable service. Preview with `--dry-run`. |

See [deployments](deployments.md) for health checks, worker draining
and automatic rollback.

## Change configuration or clean up previews

| Command | When it writes |
| --- | --- |
| `config init` | Creates a local configuration file |
| `register [flags]` | Adds a new service. Edit existing entries directly in Git. |
| `import [PROVIDER]` | Previews imported resources. `--apply` writes manifests. |
| `reap PROJECT ENV` or `reap --expired` | Prints a plan. `--execute` runs cleanup and removes successful targets' manifests. |

Read [preview cleanup](registry.md#retire-a-preview-environment)
before operating on live resources.

## Local projects and integrations

| Command | What it does |
| --- | --- |
| `dev` | Run project Makefile targets, check conventions or opt into setup files |
| `verify` | Test a registered checkout with temporary database and port allocation |
| `mcp` | Start the local MCP server over standard input and output |

## Upgrading an existing installation

- Use `deploy` for normal releases. The automated repair commands
  `restart-service`, `restore-service` and `deploy-service`, their
  `--guard` sessions and the `history --recovery` and `--operator`
  options have been removed. Review automation before upgrading.
- Remove `dev.auth` and `dev.signup` from development manifests.
  `dev auth` has been removed. Existing login files stay on disk.
  See [local credential cleanup](../SECURITY.md#old-development-logins).
- `dev init` now inspects the checkout by default. Request
  [each file explicitly](development.md#adopt-the-development-commands).
  The command no longer accepts `--force` or `--signup`.

Use your infrastructure provider to create servers and register them
once they exist. The top-level `init`, `fleet`, `brief` and
`workplace-protocols` commands and deployment notifications have been
removed. Remove `stack_dir`, `notifier` and `workplace_protocols_path`
from existing configuration files. Review scripts that use `--notify`
or deploy an environment without an explicit service or `--all`.

[Local development](development.md) · [MCP permissions](mcp.md) · [Houseparty overview](../README.md)
