# Run projects locally

Use `houseparty dev` if you want to start and test different projects
with the same commands. This feature is optional. To contribute to
Houseparty itself, follow [Contributing](../CONTRIBUTING.md).

The development manifest points to the working copy through `dev.path`.
The project's own Makefile controls how it runs. Review the checkout
before running any target.

## Use a registered project

```sh
houseparty dev list
houseparty dev check acme
houseparty dev up acme
houseparty dev status acme
houseparty dev url acme
houseparty dev logs acme
houseparty dev test acme
houseparty dev down acme
```

Use `houseparty dev contract` for the expected behavior. From a registered
working copy, the project argument can be omitted.

| Target | Expected behavior |
| --- | --- |
| `up` | Start the project, wait for readiness and tolerate a second call |
| `status` | Use the exit status to indicate readiness |
| `url` | Print the address a caller should use |
| `logs` | Return a bounded snapshot and exit |
| `test` | Run the project's tests |
| `down` | Stop the project and preserve its data |
| `verify` | Run unattended checks and write `.verify/summary.md` and step logs |
| `verify-full` | Include slower checks for CI |

## Adopt the development commands

From a trusted checkout, inspect what already exists and what Houseparty
would generate.

```sh
houseparty dev check --path .
houseparty dev init --dry-run
```

The checker can flag a missing readiness wait. Adding `--run` starts and
stops the project to exercise its behavior. It tests immediate readiness,
repeated startup and repeated shutdown.

`houseparty dev init` writes a Makefile and supporting files.
`--register` creates a new development manifest. Existing manifests are
protected even with `--force`. Review the inferred template
before accepting it.

| Template | When to use it |
| --- | --- |
| [Compose](../internal/devkit/templates/compose.mk) | Everything runs in containers |
| [Process](../internal/devkit/templates/process.mk) | A local process has its own readiness probe |
| [Hybrid](../internal/devkit/templates/hybrid.mk) | Dependencies run in containers and the app runs locally |

The [conformance workflow](../internal/devkit/templates/conformance.yml)
checks pushes and pull requests. `ARCHITECTURE_HINT.md` provides optional
guidance. The generated `.claude/verify.json` points at the project's
test command when one can be inferred.

## Isolated verification

`houseparty verify` targets a registered project's development checkout.
It requires a configured Postgres role and Vault access. It creates a
temporary database, chooses available ports, resolves development
configuration and runs `make verify`. Use `dev.ports` for additional
port variables. Read `houseparty help verify` for prerequisites.

`--full` selects the longer suite. `--status` can publish a GitHub commit
status and requires a clean tree. `--sweep` removes eligible leftover
verification databases. For Houseparty's own checks use `make verify`
or `make verify-full` directly.

## Disposable development logins

`houseparty dev auth` caches logins for local test accounts. Create an
account through the application's normal sign-up flow. Use `list`,
`add`, `get`, `worked` and `forget` to maintain the cache. A database
reset can leave stale entries. Use the least-privileged test account
and keep credentials out of shared shell history and logs.

For OAuth-only applications, use a development identity provider or a
dedicated test account. The CLI stores passwords and optional two-factor
seeds in an owner-only JSON file in plain text. `HOUSEPARTY_HOME` selects
a separate `auth.json` in that directory. [MCP](mcp.md) has no login tools.

[Commands](commands.md) · [Security](../SECURITY.md)
