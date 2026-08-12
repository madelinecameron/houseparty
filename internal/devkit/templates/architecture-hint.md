# Architecture hint — {{PROJECT}}

These are suggested defaults. If the project needs a different approach,
record the reason under [Deviations](#deviations).

Read the sections that match what you are building. A CLI has no frontend
section; a static site has no database section. Nothing here is required to be
present — it is required to be *what you use when you do use it*.

Written by `houseparty dev init`. The Makefile beside it is the development
contract and is enforced by `houseparty dev check`; this file is not enforced,
because a stack choice is a judgment and the checker only does facts.

---

## At a glance

| Layer            | Choice                                              |
| ---------------- | --------------------------------------------------- |
| Packaging        | By feature, not by layer; split a directory past ~8 |
| Service language | Go, current stable, version pinned in `go.mod`      |
| HTTP router      | `net/http` `ServeMux` — no framework                |
| Database         | Postgres 16, `database/sql` + `lib/pq`, no ORM      |
| Query building   | Hand-written SQL; `squirrel` where it is dynamic    |
| Migrations       | `golang-migrate`, numbered, `.up.sql` + `.down.sql` |
| Background jobs  | River (Postgres-backed, no separate broker)         |
| IDs              | UUID v4 for entities, ULID where order matters      |
| Logging          | `log/slog`, JSON in prod, text in dev               |
| Browser UI       | React 19 + TypeScript + Vite                        |
| Routing / data   | TanStack Router + TanStack Query                    |
| Styling          | Tailwind, fed from a shared design-tokens package   |
| JS package mgr   | pnpm, one workspace, one lockfile at the repo root  |
| Formatting       | Prettier for JS/TS/MD, `gofmt` for Go               |
| Linting          | `typescript-eslint` flat config, `go vet`           |
| Tests            | `go test` + testcontainers; Vitest + Testing Library |
| Containers       | Docker Compose for local, one compose file at root  |
| CI               | GitHub Actions, path-filtered per surface           |
| Language         | US English in UI copy, docs, prompts and comments   |

---

## Packaging and boundaries

This section is the part that is actually architecture — everything else here is
a shopping list. These rules are the same in every language, and they are what
keep a repository navigable past two hundred files.

**Package by feature, not by layer.** A directory is one *thing the product
does* — `contacts`, `billing`, `ivr` — holding everything that thing needs: its
routes, its logic, its queries, its tests. Not `handlers/` + `services/` +
`repositories/` with every feature smeared across all three. Layer packaging
makes every change touch three directories and makes no directory readable on
its own. Feature packaging makes the usual change one directory, and makes
deleting a feature `rm -rf`.

The exceptions are genuine infrastructure — `httpx`, `db`, `config`,
`middleware`. Those are layer-shaped because they have no feature: every
feature uses them and none owns them. The moment domain vocabulary appears in
one, it belongs in a feature instead.

**Three roles inside a feature, and the arrow only points one way.**

```
transport   →   service   →   store
HTTP            business        SQL
handlers        logic
```

Transport parses and validates the request, calls the service, renders the
response — and never touches SQL. Store executes queries and returns domain
types — and never writes an HTTP status or imports a transport type. Service
knows about neither: no `http.Request`, no `*sql.DB`, plain values in and out.

That arrow is the whole of hexagonal architecture worth keeping. The dependency
rule is what buys testability and what stops a schema change from surfacing in
a handler. The ceremony usually shipped alongside it — a `ports/` package, a
`domain/` package, one interface per file, an adapter directory per driver —
buys very little at this size and costs roughly a 4× file count. So keep the
arrow and skip the taxonomy: declare an interface **in the package that
consumes it**, in the file that consumes it, listing only the methods that file
actually calls. A package whose only job is to hold interfaces is a smell in
any language, and in Go it is also an import cycle waiting to happen.

**Split a directory before it stops being navigable.** Past roughly eight
non-test files a directory is no longer a unit anyone reads; it is a pile
people grep. Split it.

Look for a shared filename prefix. If a directory contains
`reports_api.go`, `reports_export.go` and `reports_store.go`, consider grouping
them in a `reports` package.

**Then stop.** A directory holding one file is worse than the flat version it
replaced — it adds a navigation level and an import path to express nothing.
Split when there is something to split *into*. Three levels below a feature is
almost always someone modeling an org chart.

**Tests live beside what they test.** `deals_test.go` next to `deals.go`,
`Deals.test.tsx` next to `Deals.tsx`. A top-level `__tests__/` or `tests/`
directory is the same flat-folder problem wearing a different name: it grows
without limit, and the distance it puts between a change and its test is
exactly the friction that stops people writing one.

## Services (Go)

**Go, current stable.** Pinned by `go` in `go.mod`, and CI reads the version
from that file rather than repeating it — a version in two places is a version
that disagrees with itself.

**`net/http` and nothing else.** `http.ServeMux` has had method-and-wildcard
patterns since Go 1.22 (`mux.Handle("GET /api/v1/deals/{id}", …)`), which was
the last real reason to pull in a router. Middleware is
`func(http.Handler) http.Handler`. No chi, no gin, no echo.

**Components own their routes.** Every feature package implements one small
interface and `main` is the only place that constructs them and wires their
dependencies:

```go
type Component interface {
    Register(mux *http.ServeMux) // patterns include the method
    Name() string                // for logs and Close ordering
    Close(ctx context.Context) error
}
```

A component that participates in readiness also implements
`Ready(ctx) error`. This is what keeps `main.go` a wiring file instead of an
application, and it is what makes the route table enumerable — see
[The API is generated](#the-api-is-generated).

**Layout.**

```
cmd/<binary>/main.go        one directory per binary; wiring only
internal/<feature>/         one directory per thing the product does
  component.go              Register(mux) — this feature's route table
  <topic>.go                transport + service for one topic
  <topic>_test.go           beside it
  store.go                  SQL, splitting to <topic>_store.go as it grows
internal/<feature>/<sub>/   once the feature outgrows one directory
internal/httpx/             response helpers and the error envelope
internal/db/                pool, tx helpers, migrations, pg error mapping
internal/config/            env → typed struct, validated at boot
internal/middleware/        auth, CORS, request ID, logging
migrations/                 NNNN_name.up.sql / NNNN_name.down.sql
```

A feature that outgrows one directory keeps its `component.go` at the top —
that file is the feature's public surface, and one route table per feature is
what keeps `main.go` a wiring file. Subpackages below it are internal detail
and register nothing themselves.

**Errors on the wire are one shape.** Every failure, from every endpoint:

```json
{
  "error": {
    "code": "invalid_request",
    "message": "human-readable, safe to show",
    "details": {},
    "request_id": "…"
  }
}
```

`code` is a documented enum. Generic codes (`unauthorized`, `forbidden`,
`not_found`, `invalid_request`, `upstream_error`, `internal`, `rate_limited`)
live in `httpx`; domain codes live as named constants in the component that
owns them. Never write a code as an inline string literal — a test should fail
if you do, because the published list of codes is produced from the source and
a literal is invisible to it.

**Lists are one shape too.** The resource under its own key, plus a cursor that
is always present and `null` on the last page:

```json
{ "contacts": [...], "next_cursor": null }
```

Cursor pagination, not offset. One shape for every list means one client-side
type (`ListResponse<K, T>`) instead of four.

**Paths are versioned from day one**: `/api/v1/…`. Health is
`{{HEALTH_PATH}}` (liveness — is the process up) and `/readyz` (readiness —
can it serve, which means dependencies answered).

**Config is environment variables, read once, at boot.** One `config` package
parses them into a typed struct and returns an error listing everything wrong,
rather than each package reaching for `os.Getenv` when it happens to need
something. A missing required secret must refuse to boot; an optional feature
whose credentials are absent must start with the feature reported as
unconfigured, not crash and not silently pretend to work. Every variable gets a
default in the compose file (`${FOO:-sane-default}`) except secrets, which get
`${FOO}` so their absence is loud.

**Secrets are never in the repo.** Not in compose, not in CI YAML, not in a
committed `.env`. `.env.example` lists the names with empty or obviously-fake
values; the real ones come from the environment.

## Data

**Postgres.** One database, version-pinned image (`postgres:16-alpine`), and a
healthcheck that waits for the *named database* rather than just the server:
`pg_isready -U app -d app`. Without `-d`, `pg_isready` succeeds while
initialization is still running and everything downstream races it.

**No ORM.** `database/sql` with `lib/pq`, hand-written SQL in the component's
store. `squirrel` earns its place only where the query is genuinely dynamic —
optional filters, variable `IN` lists. If you find yourself building a static
query with a builder, write the string.

**Migrations are `golang-migrate`, numbered, and reversible.** Every `.up.sql`
has a `.down.sql` that actually works. They run as a one-shot compose service
that must exit 0 before the server starts, so the schema is current by the time
anything binds a port. The server does not migrate on start in compose
(`MIGRATE_ON_START=false`); it may in production, but only from one replica.

**IDs**: UUID v4 for entities, ULID where lexical ordering by creation time is
useful (events, messages, anything appended). Never a bare auto-increment on
anything that appears in an API path.

**Timestamps** are `timestamptz`, always UTC, always named `*_at`.

## Background work

**River.** Jobs live in Postgres, so there is no Redis, no separate broker, and
no second durability story to reason about — a job enqueued in the same
transaction as the row it is about either both happen or neither does. Workers
run in the API process by default; split them into their own binary only when
you can name the reason.

Anything reaching a third party is a job, not an inline call in a request
handler. Jobs are idempotent and bounded by max attempts.

## Browser UI

**React 19 + TypeScript + Vite.** `pnpm dev` is Vite; `pnpm build` is
`tsc -b && vite build` so a type error fails the build rather than shipping.

**TanStack Router** for routes, **TanStack Query** for server state. React
state is for what is genuinely local to a component. There is no Redux, no
Zustand, no context-as-a-store — if it came from the API, Query owns it,
including its cache key, its invalidation and its loading state.

**Tailwind**, with the palette coming from a shared tokens package rather than
from hex literals in class names. Colors are named for what they are *for*
(`brand`, `accent`, `danger`, `canvas`, `ink`, `line`, `surface`) and not for
what they look like — "navy" does not survive a rebrand, "brand" does. Tokens
are declared as space-separated RGB channels so Tailwind's alpha modifiers work
(`bg-brand/40`); a plain `var()` color with an opacity modifier silently
compiles to nothing.

**Vite proxies the API in dev** (`server.proxy: { "/api": "http://localhost:{{PORT}}" }`)
so the browser is same-origin and CORS stays off in development. If the app
needs a cross-origin allowlist in production, that is a config value, defaulting
to empty.

**Layout.**

```
src/features/<feature>/   the route, its components, its hooks, its tests
src/components/ui/        generic primitives only: Button, Dialog, Table
src/api/                  client, generated types, shared query keys
src/lib/                  pure helpers, no React
src/shell/                app chrome: nav, layout, error boundary
```

Keep components with the feature that uses them. Move a component to
`components/ui/` when a second feature imports it. Keep page-specific
components beside their routes.

**Tests are Vitest + Testing Library**, `jsdom`, `globals: true`. Coverage is
reported in CI and not gated — a coverage gate teaches people to write tests
that move the number.

## Repository layout

One repository, one pnpm workspace at the root, one lockfile. Even with a
single frontend, this is where you end up the moment there are two, and the
cost today is a four-line `pnpm-workspace.yaml`.

```
src/server/      the Go service
src/web/         the browser console
packages/        shared JS: tokens, eslint config, API client core
deploy/          production compose, reverse proxy config, deploy script
docs/            specs, plans, generated API reference
scripts/         local dev helpers
Makefile         the development contract (houseparty dev check)
docker-compose.yml
```

Shared JS goes in `packages/` as a `workspace:*` dependency the moment a second
consumer appears — two copies of the same lint config diverge on the small
things immediately, and the differences are entropy rather than intent. Shared
packages are private, unversioned, and export TypeScript source directly; there
is no build step between workspace packages.

`pnpm install` always installs the whole graph, and every install — local, CI,
Makefile — uses `--frozen-lockfile`, so `make` and CI cannot disagree about what
is installed.

## The API is generated

Because the route table is enumerable Go, the OpenAPI spec is generated from it
rather than hand-written beside it, and CI regenerates and fails on any diff.
The TypeScript types the frontend imports are generated from that spec. This is
the whole reason to keep routes in a `Register(mux)` method: it makes the
contract a build artifact instead of a promise.

Response *shapes* are proved by captured fixtures — real responses from a real
server against a real Postgres, normalized (UUIDs, timestamps and ULIDs
rewritten to fixed placeholders) and committed. The same fixtures are replayed
through each non-Go client's decode path, so a DTO that drifts from the server
fails a test rather than a customer.

Adopt this once there is a second consumer of the API. Before that it is
overhead.

## Formatting, linting, testing

- **Prettier** for everything it handles. Config is 2-space, double quotes,
  semicolons, trailing commas, 80 columns. One `pnpm format:check` at the root
  covers the whole repo; CI runs it before anything slower.
- **`.editorconfig`** at the root: LF, UTF-8, final newline, trim trailing
  whitespace, 2-space default, tabs for Go and Makefiles.
- **ESLint flat config**, one shared base in `packages/eslint-config` extended
  by each app. Apps add only what they genuinely need.
- **Go**: `gofmt`, `go vet ./...`, `go build ./...`, `go test ./...`.
- **Go integration tests use testcontainers**, against a real Postgres. Mocking
  the database means testing the mock; the runners ship Docker, so there is no
  reason to.
- Coverage is **reported, not gated**, in both languages.
- **US English** in UI copy, docs, prompts, comments and identifiers:
  `color`, `behavior`, `initialize`, `catalog`, `judgment`. Agents copy the
  dialect of what they read first, so one British spelling spreads across the
  repo.

## CI

GitHub Actions, one workflow, **path-filtered per surface** so a frontend-only
change does not run the Go suite and a failing check blocks only what it
covers. Concurrency cancels superseded PR runs and never cancels a deploy.

Anything generated and committed — API spec, types, reference HTML — is
regenerated in CI and the job fails on a diff. That is what keeps "run `make
api` and commit the result" from being a thing people forget.

A check that goes red for reasons unrelated to the change teaches everyone to
re-run CI until it passes. Jobs that depend on absent secrets (fork PRs, repos
without that integration) skip themselves rather than fail.

## Local development

`docker-compose.yml` at the root brings up datastores and, where the shape calls
for it, the service. Every service that runs your code has a **healthcheck** —
not just Postgres. `compose up --wait` returns as soon as the services it knows
about are healthy, so a missing healthcheck on the app means `up` reports
success while nothing is serving. This is the single most common defect the
development contract exists to catch.

The Makefile beside this file is the interface: `up`, `down`, `nuke`, `logs`,
`status`, `url`, `test`. Whatever else you add, those keep working, because
`houseparty dev check` and everything built on it call them.

## Deployment

Containers on a plain host behind Caddy, deployed by SSH from CI. Blue/green
for the API, with both colors defined from one YAML anchor so they cannot
drift apart. Production compose, reverse proxy config and the deploy script all
live in `deploy/` and are validated in CI — a compose file that stops
interpolating takes every subsequent compose command on the box with it,
including the one you would use to look at the damage.

Reach for a managed platform when the operational load justifies it, not before.

---

## Deviations

Record every departure from the above here — what, and why. One paragraph is
enough. An unexplained deviation reads as a mistake to everyone who arrives
later, and gets "fixed".

<!-- Example:
**Python instead of Go for the service.** The whole job is orchestrating
scikit-learn models that have no Go equivalent, so the service is FastAPI +
uv + ruff. Everything above the language line — error envelope, list envelope,
versioned paths, Postgres, generated spec — is unchanged.
-->

_(none yet)_
