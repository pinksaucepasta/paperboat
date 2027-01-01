# Working on Paperboat

Paperboat gives people access to their own machines: terminals, SSH, files, tunnels and encrypted environment variables.
Machines talk to each other directly or through a relay, always end-to-end encrypted. A web tunnel is the exception: the edge
ends its TLS.

These are the things the code does not tell you. [CONTRIBUTING.md](CONTRIBUTING.md) applies to agents too.

## Where things are

| Path | What | Check what you changed |
|---|---|---|
| `cli/` | `pb` and the service on each machine | `cd cli && go test ./internal/<package>` |
| `server/` | control plane; read [server/AGENTS.md](server/AGENTS.md) first | `cd server && go test ./internal/<package>` |
| `relay/`, `edge/` | relay for private connections; edge for tunnels | `cd edge && go test ./internal/<package>` |
| `helper/` | `pbh`, which installs and updates a self-hosted server | `cd helper && go test ./...` |
| `shared/` | Go code that two or more of these use | the tests of every module that imports it |
| `console/`, `admin/`, `packages/ui/` | web console, admin panel, what both share | `bun run check` in that folder |
| `marketing/`, `status/`, `docs/site/` | website, status page, documentation | `bun run check` in that folder |
| `app/` | Android app (Flutter); its Go part is `cli/appcore/` | `flutter analyze && flutter test test/<file>` |

Each package's README has its design, settings and layout. [DESIGN.md](DESIGN.md) is how console and admin look and speak: read it before
you change a screen.

## Commands

```sh
make test                     # vet and unit tests of all Go modules
bun install && bun run check  # all web packages: format, lint, types, tests
make dev                      # all of Paperboat on this computer; needs Docker, data in .dev/
tools/ci/job.sh               # lists what CI runs, with the race detector and the policy checks
```

`.go-version` is the only Go release that builds here. Some CI jobs change the machine they run on: read a job before you run it.

## Code

- Make the smallest complete change. Reuse what exists, delete rather than add, and change every caller and test with it.
- Keep one owner for each piece of state and one way to do each thing. No dead code, no placeholders.
- An error names the step that failed and what the person can do. Callers branch on types, never on error text.
- Bound everything: timeouts, sizes, retries. Clean up processes, files and locks on every way out.
- Write no domain or address into code. They come from configuration; tests use `example.test`.
- Clients ignore fields they do not know in the server's answers and check those they use. Signed claims are exact: an unknown one
  could be a restriction.
- A comment says why, briefly.
- A change in behaviour has a test that fails without it, in the package that owns the behaviour.

## Generated files

Change the source and run the generator; CI compares.

| File | Source | Generator |
|---|---|---|
| `cli/internal/manpages/`, `helper/internal/manpages/`, `docs/site/reference/` | the commands' help texts | `go test ./cmd/pb -run '^TestCLIReference$' -args -update-cli-docs` in `cli/`; `./cmd/pbh` in `helper/` |
| `api-schema.d.ts`, `api-responses.generated.json` | `server/docs/openapi.json` | `bun run api:types && bun run api:responses` in `console/` |
| `server/internal/db/dbsqlc/` | `server/internal/db/queries/` | `sqlc generate` in `server/` |
| `packages/ui/components/ui/` | the shadcn registry | `bunx shadcn add`; never edited by hand |

## Never

- Never print or commit credentials, keys, environment values, `.dev/`, or what a terminal or file contains.
- Never weaken or skip a test to get a green run, and never rerun a failure until it passes.
- Never act on a resource before the exact caller is authorized for it.
- Never switch a trust boundary silently, and never call traffic end-to-end encrypted that an edge decrypts.
- Never push to `main`, tag or start a release. Open a pull request when you are asked to.
- Never report a vulnerability in an issue or pull request: [SECURITY.md](SECURITY.md).
