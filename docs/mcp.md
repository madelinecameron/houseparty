# Use Houseparty from an MCP client

Houseparty can run as a local Model Context Protocol (MCP) server over
standard input and output. You can use the CLI independently of MCP.

**Connect only a trusted client.** Some tools run commands in a checkout,
change manifests or return saved development credentials. The tool
classes describe behavior. Enforce permissions in your client and
operating environment.

## Start with the fictional registry

Build the CLI with `make build`. Configure your client's stdio server
entry with the absolute path to `bin/houseparty`. Use the arguments
`--registry`, the absolute path to `examples/registry` and `mcp` in that
order. Use a separate `HOUSEPARTY_HOME` and limit inherited credentials.

Start with `houseparty_ls` and `houseparty_find` for `acme/prod`.
Ask `houseparty_join` for the plan for `web`. Expect a Tailscale SSH
command. The server returns the plan without opening a terminal.
Even with example manifests, live inventory tools can use locally
available provider credentials.

## Tools and effects

| Class | Tools | Scope |
| --- | --- | --- |
| Read | `houseparty_ls`, `houseparty_find`, `houseparty_previews` | Registry details, ordinary environment values and preview expiry |
| Read | `houseparty_status`, `houseparty_cost`, `houseparty_fleet` | Live inventory, costs and installed tools where configured |
| Read | `houseparty_dev_list`, `houseparty_dev_check` | Working copies and development checks |
| Read | `houseparty_auth_get` | **Stored development password and any TOTP seed** |
| Plan | `houseparty_join`, `houseparty_deploy` | Connection and deployment commands |
| Plan | `houseparty_provenance`, `houseparty_reap` | How to read a revision or clean up a preview |
| Act | `houseparty_register` | Write a registry manifest |
| Act | `houseparty_dev_run` | Execute a project command in a local checkout |
| Act | `houseparty_auth_add`, `houseparty_auth_worked` | Create or update login cache entries |

Review plans before running them. An MCP client with its own shell
access can also execute commands outside these tools. Limit access to
the working copies and accounts it needs. Use disposable development
accounts and review what the client stores in its logs.

[Core tool definitions](../internal/mcp/tools.go) · [Development tools](../internal/mcp/devtools.go) · [Security](../SECURITY.md)
