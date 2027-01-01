# Working on the server

[README.md](README.md) explains the design. `server/ee/` has a commercial licence and is not in the self-hosted build: nothing outside it may
import it.

## Migrations run on a live database

- Keep locks short: start schema changes with `SET lock_timeout = '5s'`, change one table per migration, and never mix it with
  changes to rows.
- Add foreign keys and checks as `NOT VALID` and validate them in a later migration. Fill in old rows in small batches.
- Drop a column one release after the code stopped reading it: the previous server still runs while the new one starts
  ([migrations and rollback](../tools/release/README.md#migrations-and-rollback)).
- Take `SELECT pg_advisory_xact_lock(1885686843)` before you touch a table whose triggers lock shared host names. Without it two
  migrations can block each other.
- Never change a migration that a release contains. Add another.

## API

[docs/openapi.json](docs/openapi.json) is the contract. Change it in the same commit as the handler, then regenerate the console's types.
