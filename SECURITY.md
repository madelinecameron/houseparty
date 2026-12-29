# Security

## Report a vulnerability privately

Use [GitHub private vulnerability reporting](https://github.com/madelinecameron/houseparty/security/advisories/new).
Include the revision, operating system and a minimal reproduction with
fictional data. Keep tokens, production manifests, login caches and
unsanitized logs out of public issues.

## Before using a real registry

- Treat the registry as executable code. Review changes to hosts, scripts,
  hooks, file destinations and cleanup paths. Use a least-privileged
  account. A `script` deployment runs on the machine invoking Houseparty.
- Keep the registry private. Store [secret references](docs/registry.md#keep-credentials-out-of-git)
  in `secrets`. Plain `env` and `deploy.env` values can appear in inventory
  and MCP responses. Validation cannot identify every credential.
- Review the exact target and command with `join --dry-run` or
  `deploy --dry-run`. A plan may reveal internal hostnames, paths,
  commands and secret reference names. Review output before sharing it.

## Where sensitive data can live

| Operation | Protect |
| --- | --- |
| Managed database connection | The resolved URL can be passed to the database client in its process arguments. Use a trusted local machine. |
| Compose or files deployment | The target's `app.env` and any subset files can contain resolved values. Protect the account, backups and Docker login state. |
| Server generation | `init --dry-run` writes nothing. Keep any bootstraps generated with older versions private and check them for embedded Tailscale keys. Current scripts read `TS_AUTHKEY` at runtime. |
| Local development | Protect test login caches, verification output, generated files and runtime logs. Use disposable accounts. |
| Integrations | Check where deployment records, metrics, webhook payloads and client transcripts are sent or retained. |

## MCP access

Treat an MCP client as a local user. A read tool can return stored passwords
and TOTP seeds. Action tools can write manifests or execute commands in
a working copy. Restrict filesystem access, inherited credentials and
available tools. Review [MCP tools and permissions](docs/mcp.md) before
connecting a client.
