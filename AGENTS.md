# Working on Paperboat

For coding agents. People start with [CONTRIBUTING.md](CONTRIBUTING.md), which applies to agents too.

Paperboat gives people access to their own machines: terminals, SSH, file transfer, tunnels and encrypted environment
variables, end-to-end encrypted and peer-to-peer where the network allows. The table in [README.md](README.md#how-its-built)
says which package does what; each package's README says how it works and how to run and test it.

## Build and test

```sh
make build                       # programs in .build/
make test                        # vet and unit tests of the Go modules
make dev                         # the whole of Paperboat on this computer
bun install && bun run check     # console, admin panel and sites: format, lint, types, tests, build
tools/ci/job.sh <job>            # what a CI job runs; without a job it lists them. Some change the machine: read it first
```

The Go modules are tied together by `go.work`, the web packages by the Bun workspace in `package.json`. `.go-version` is
the only place that names the Go release.

## Code

- The smallest complete change. Reuse what exists, prefer deleting to adding, and change every caller and test with it.
- One owner for each piece of state, one way to do each thing. No dead code, no placeholders.
- Errors name the step that failed and what the user can do. Callers branch on types, never on error text.
- Bound everything: timeouts, sizes, retries. Clean up processes, files and locks on every way out.
- No hardcoded domains or addresses. They come from configuration; tests use `example.test`.
- Clients ignore fields they do not know in server responses and still check those they use. Signed claims are exact: an
  unknown one could be a restriction.
- Comments say why, in one line.
- Every change has a test that fails without it, in the package that owns the behaviour. Never weaken a test to pass.

## Migrations on a live database

- Keep locks short: start DDL with `SET lock_timeout = '5s'`, one table per migration, and never mix it with row changes.
- Add foreign keys and checks as `NOT VALID` and validate them in a later migration. Run backfills in bounded batches.
- Drop a column one release after the code stopped reading it ([tools/release/README.md](tools/release/README.md#migrations-and-rollback)).
- Before touching tables whose triggers lock shared names, take `SELECT pg_advisory_xact_lock(1885686843)`.

## Security

- Never print or commit credentials, keys, environment values, or what a terminal or file contains.
- Authorize the exact resource before acting on it.
- Never switch a trust boundary silently, and never call traffic end-to-end encrypted that an edge decrypts.
