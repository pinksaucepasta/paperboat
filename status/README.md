# status

## What it is

The public status page, built never to show a wrong status. It is a static Astro page and one Cloudflare Worker
that checks the service from outside and decides what the page says.

## How it works

```
cron, every minute ──> checks ──> lib/decide.ts ──> D1 ──> page, /api/v2/*, /api/feed.xml, mail
probe devices ── signed reports ──> admin-only results and alerts
```

- **The Worker alone decides the public page.** It runs the checks named in the `CHECKS` secret and connects to every
  node in the server's inventory. Probe devices run user paths; their results only reach the admin view and alerts.
- **Rules** (`lib/decide.ts` and its tests): three failed checks in a row turn a unit red, five passes in a row turn
  it green, and no result for three minutes shows as delayed, never green. A failure of the Worker's own internet
  connection is not counted.
- **Rows** are one per service per region, never one per host.
- **Edges** are checked by a TLS request, **relays** by a TCP connect: a relay's certificate is pinned, which a
  Worker cannot verify.
- **Public API:** the Atlassian Statuspage v2 endpoints under `/api/v2/`, read-only, so tools that read other status
  pages read this one. `/api/page` is the page's own data and may change with it.

### Problems

What is wrong with our own production, seen from outside. Nothing of it is in the product or in what self-hosters
install. Edges and relays, the site, GitHub, deploys and probe devices report to the Worker; `lib/problems.ts` turns
the reports into one list, and its `RULES` table alone says what is mailed and when. Posts that fail the signature
check are listed and never mailed.

## Run it

From `status/`, after `bun install` at the repository root:

```sh
bun run build
npx wrangler dev --config dev/wrangler.staging.jsonc --local --test-scheduled
```

Trigger the cron with `GET /cdn-cgi/handler/scheduled`. `dev/seed.mjs` fills a demo database and `node dev/serve.mjs`
serves the built page against it. Workers Builds deploys from git; `deploy.sh` does the first deploy and sets secrets
and variables.

## Test it

```sh
bun run test      # the rules, the Worker and the Statuspage API shape
bun run check     # types of the Worker and the page
```

`drill.py` stops and starts a staging stack and records what the page showed.

## Settings

Bindings and the cron are in `wrangler.jsonc`, whose header lists every secret and variable. `deploy.sh` reads them
from files outside the repository and says which at its top. The components and their units are in
`config/components.ts`.

## Layout

| Path | What |
|---|---|
| `worker.ts` | the Worker: static assets, routes and cron |
| `lib/` | the rules, checks, storage, mail and APIs |
| `config/` | components, units and who decides each |
| `src/` | the page (Astro), using [`../brand`](../brand/README.md) |
| `test/` | tests and recorded fixtures |
| `dev/` | local and staging harness |
| `public/` | favicons |

## Licence

MIT, see [LICENSE](../LICENSE).
