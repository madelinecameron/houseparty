# Contributing to Houseparty

Use Git, Make and Go 1.26.12 or newer. From a checkout, build the CLI
and try a change against the fictional registry.

```sh
make build
bin/houseparty --registry examples/registry validate
bin/houseparty --registry examples/registry deploy acme prod web --dry-run
```

## Check your change

- `make lint` formats Go files, runs vet and runs tests.
- `make verify` checks module integrity, formatting, vet, unit tests,
  builds for supported platforms and a smoke test on the examples.
- `make verify-full` adds the race detector and matches CI. Use a
  supported platform with a C compiler.

For documentation changes, run the examples you edit with fictional data.
Check Markdown links and keep the [first service walkthrough](docs/first-service.md)
usable without credentials. Keep the README focused on evaluating and
trying the CLI. Put detailed behavior in the linked task guide.

## Open a pull request

Run `make verify-full` and include `.verify/summary.md` in the pull
request body. Individual logs are under `.verify/`. Explain the behavior
you changed, include a test for code changes and show user-visible
results with fictional data.

Use example domains and synthetic identifiers in fixtures. Keep private
registry data and provider responses out of commits. Follow
[Security](SECURITY.md) for vulnerability reports.
