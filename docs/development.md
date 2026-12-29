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

Start in a trusted checkout. Both commands inspect the project without
starting the app or writing files.

```sh
houseparty dev init
houseparty dev check --path .
```

`dev check --run` also starts and stops the project to test readiness,
repeated startup and repeated shutdown. Review the Makefile first.

If the project already has a Makefile, keep its recipes. Register its
path in a new `dev.yaml` with the following command. Remove `--dry-run`
to write the file. Review the local path before sharing the entry.

```sh
houseparty dev init --project acme --register --dry-run
```

If you need a Makefile, supply the commands you already use. For example,
a local server that listens on port 8000 and serves `/health` can use
the following setup.

```sh
houseparty dev init --makefile --run './start' --test './test' \
  --port 8000 --health /health --dry-run
```

Choose `--shape compose` for a containerized app or `--shape hybrid`
for a local process with containerized dependencies. The default is
`process`. For process and hybrid projects Houseparty asks for the start
command interactively. Scripts must pass `--run`. Add `--test` to
include a test target.

Pass `--ci` to add a [GitHub Actions check](../internal/devkit/templates/conformance.yml)
for an existing or newly requested Makefile. It installs a pinned Houseparty revision. Review the
preview and omit `--dry-run` to write the requested files. Existing
Makefiles, workflows and manifests are preserved.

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

[Commands](commands.md) · [Security](../SECURITY.md)
