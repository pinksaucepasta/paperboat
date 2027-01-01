# server

## What it is

The Paperboat control plane: accounts, teams, machines, authorization, tunnel policy, billing and metering.
Terminal, file and tunnel traffic does not pass through it; it decides who may do what and connects the ends.

## How it works

```
console, admin, pb, app ── HTTPS ──> server ── PostgreSQL
relay, edge, machines   ──────────>    │
                                       └── mail, S3 storage, DNS, certificates
```

- **Two builds.** `./ee/cmd/paperboat-server` is the full server, the one we run and release.
  `./cmd/paperboat-server` is the core without [`ee/`](ee): it has its own sign-in and no plan limits. Nothing outside
  `ee/` may import it (`tools/check_server_core.py`). A database used by the full server is refused by the core.
- **Data.** SQL is in `internal/db/queries`, turned into Go by `sqlc`. Goose runs the migrations in
  `internal/db/migrations`, forward only: [how to add one](#how-to-add-a-migration).
- **Names.** Every public name derives from one domain (`internal/config/domain.go`). Put that domain on the
  [Public Suffix List](https://publicsuffix.org/submit/): customers' tunnels are subdomains of it.
- **Email** addresses are lowercased and lose a `+` suffix, so aliases are one account.
- **API.** [docs/openapi.json](docs/openapi.json) is the schema of record, [docs/api.md](docs/api.md) the guide to it.

## Run it

`make dev` at the repository root runs the server with PostgreSQL, the console, the admin panel and a node. To run it
against your own PostgreSQL, put the settings in `server/.env.local`:

```sh
make migrate                                    # apply migrations
make run CONFIG=config/local.example.json       # the full server; needs WorkOS test credentials
make build                                      # compile every package
```

In production the server runs under [`pbh`](../helper/README.md), which upgrades it beside the serving one.

## Test it

From `server/`, with `ripgrep` installed:

```sh
make test       # unit tests; PostgreSQL tests are skipped without a database
make check      # source rules, metrics, formatting, generated code, vet, tests and build
make generate   # regenerate database code after changing queries or migrations
```

PostgreSQL tests need a disposable PostgreSQL 17 database named `lane_test`, on a server where the role may create
databases. Never point this at a database you care about: tests erase data.

```sh
PAPERBOAT_TEST_DATABASE_DSN='postgres://localhost:5432/lane_test?sslmode=disable' make test
```

The tests erase whole schemas, so `make test` gives every package its own database (`../tools/ci/pg-test-exec.sh`). Use
it, with `go test -exec`, when you run `go test` yourself.

### How to add a migration

`internal/db/migrations/00001_schema_*.sql` to `00013_schema_*.sql` create the schema of an empty database, one file per
area with its tables, functions, views and triggers, and the foreign keys last. They are not changed any more: every
change is a new file.

1. Take the next number, five digits, and say what it does: `00014_add_machine_note.sql`. Begin it with `-- +goose Up`,
   and put `-- +goose StatementBegin` and `-- +goose StatementEnd` around a function. There is no Down: a rollback keeps
   the new schema.
2. The previous server runs on the new schema during an upgrade. Follow the
   [rules for a live database](../AGENTS.md#migrations-on-a-live-database), and mark what that server cannot run with as
   [post-deploy](../tools/release/README.md#migrations-and-rollback). Post-deploy files have the highest numbers.
3. Run `make generate`, and the tests of `internal/db` with a database: they check these rules on every new file.

## Settings

Settings come from built-in defaults, an optional JSON file and `PAPERBOAT_*` environment variables; secrets may
also be files, named `<NAME>_FILE`. [`deploy/.env.example`](deploy/.env.example) describes them and
`paperboat-server settings` lists every name. Fixed limits and lifetimes are in `internal/config`.

## Layout

| Path | What |
|---|---|
| `cmd/paperboat-server/` | the core server |
| `cmd/paperboat-dev/` | `make dev`: everything on one computer |
| `ee/` | the commercial part: billing, team single sign-on and the full server's command |
| `internal/httpapi/` | the HTTP API |
| `internal/db/` | migrations, queries and generated code |
| `internal/config/` | defaults and settings |
| `internal/limits/` | product limits per plan |
| `config/` | example configuration |
| `deploy/` | the container image and example settings |
| `docs/` | API description, team roles and audit events |

## Licence

AGPL-3.0, see [LICENSE](LICENSE), except [`ee/`](ee): using it in production needs a commercial subscription, see
[ee/LICENSE](ee/LICENSE).
