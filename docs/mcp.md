# Use Houseparty from an MCP client

Houseparty runs as a local Model Context Protocol (MCP) server over
standard input and output. By default, it reads the registry and returns
catalog entries and plans. Use a trusted client and registry.

## Start with the fictional registry

Build the CLI with `make build`. Set your client's stdio command to
the absolute path to `bin/houseparty`. Pass these three arguments in order.

```text
--registry /absolute/path/to/examples/registry mcp
```

Start with `houseparty_ls` and `houseparty_find` for `acme/prod`.
Ask `houseparty_join` for the plan for `web`. Expect a Tailscale SSH
command that you can review and run yourself.

## Default tools

| Tools | Effect |
| --- | --- |
| `houseparty_ls`, `houseparty_find` | Registry catalog including service identities, destinations and lifecycle status |
| `houseparty_previews` | Preview expiry and automatic cleanup policy |
| `houseparty_join`, `houseparty_deploy` | Connection and deployment plans |
| `houseparty_provenance`, `houseparty_reap` | Revision lookup and preview cleanup plans |

For `houseparty_deploy`, pass exact project and environment names and
either a service name or `"all": true`. Deployment and cleanup plans
identify targets without returning scripts, hooks or cleanup arguments.
Use the CLI to inspect the actual commands locally. Secret references
stay unresolved. Keep credentials out of literal manifest values.

If registry validation fails, run `houseparty validate` locally for details.

## Optional tools

Add each flag after `mcp` in the server launch arguments. The server
uses these permissions for both `tools/list` and direct `tools/call`
requests.

| Flag | Tools | Effect |
| --- | --- | --- |
| `--allow-registry-writes` | `houseparty_register` | Add new services to a valid registry. Edit existing services directly in Git. |
| `--allow-worktree-reads` | `houseparty_dev_list`, `houseparty_dev_check` | Inspect local working copies and read their development contracts |
| `--allow-local-exec` | `houseparty_dev_run` | Run a supported Make target for one named project with the server process’s environment and filesystem access |
| `--allow-live-inventory` | `houseparty_status`, `houseparty_cost` | Query configured services and provider APIs using available credentials. May invoke native inventory clients such as Tailscale and AWS |

Development login management is available through `houseparty dev auth`
in the CLI. `HOUSEPARTY_HOME` selects an isolated `auth.json` for the
CLI. With that variable unset, the CLI honors `HOUSEPARTY_AUTH_FILE` or
uses the OS user config directory.

[Core tool definitions](../internal/mcp/tools.go) · [Development tools](../internal/mcp/devtools.go) · [Security](../SECURITY.md)
