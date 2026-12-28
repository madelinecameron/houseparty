# Agents

## Before you open a PR

Run `make verify` and paste `.verify/summary.md` into the PR body.

- `make verify` exits 0 when the change is shippable. It checks dependencies,
  formatting, vet, unit tests and the build, then smokes the built binary
  against `examples/registry`. It takes well under a minute.
- `make verify-full` adds the race detector. CI runs exactly this target.
- Both write `.verify/summary.md` (one row per step) with each step's log and
  the test coverage beside it. When a step fails, its log is
  `.verify/<step>.log`.

houseparty has no database and listens on no port, so `DATABASE_URL` and `PORT`
are not used. The smoke step uses its own `HOUSEPARTY_HOME` under `.verify/`,
so it never reads this machine's config or the real registry.

Never deploy from a verify run. `deploy` is only called with `--dry-run`.
