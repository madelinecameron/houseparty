# Security

## Report a vulnerability privately

Use [GitHub private vulnerability reporting](https://github.com/madelinecameron/houseparty/security/advisories/new).
Include the revision, operating system and a minimal reproduction with
fictional data. Keep tokens, production manifests and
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
| Local development | Protect verification output, generated files and runtime logs. |
| Integrations | Check where deployment records, metrics and client transcripts are sent or retained. |

## MCP access

Start with the default catalog and plans. Enable registry writes, worktree reads,
project commands and live inventory separately. A project command can
access anything available to the server account, including local files.
Review [MCP tools and permissions](docs/mcp.md) before granting access.

## Old development logins

Earlier builds could store disposable application passwords and two-factor
seeds together in a plaintext JSON file. Upgrading leaves those files alone.
If you used `dev auth`, check the location you configured with
`HOUSEPARTY_AUTH_FILE`, any `HOUSEPARTY_HOME/auth.json` files and the
Houseparty directory under your operating system’s user config directory.
Retire the test accounts and remove unused copies. If you used a real
account, change its password and replace its two-factor seed.
