# Security

Use [private vulnerability reporting](https://github.com/madelinecameron/houseparty/security/advisories/new)
to contact the maintainers. Include the revision, operating system and a
minimal reproduction using fictional data. Keep tokens, logs containing
credentials and production manifests out of public issues.

## Trust boundaries

- Review registry changes before deploying. Commands, hooks, retirement paths
  and file destinations can alter the target host. Use a least-privileged
  deployment account and inspect the dry run.
- Keep secret values outside Git. Reference them under `secrets`. Both `env`
  and `deploy.env` contain plain values visible in inventory and MCP responses.
  Validation catches some mistakes and cannot identify every credential.
- Treat an MCP client as a local user. Development tools can execute commands
  in a checkout, change manifests and read saved login details, including
  passwords and TOTP seeds. Use disposable accounts and trusted working trees.
- Keep generated files, development login caches, verification output and
  runtime logs private. Review output before sharing it.
