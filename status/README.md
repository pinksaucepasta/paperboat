# status

## What it is

The public status page, built never to show a wrong status. It is a static Astro page and one Cloudflare Worker
that checks the service from outside and decides what the page says.

## How it works

```
cron, every minute ──> checks ──> lib/decide.ts ──> D1 ──> page, /api/v2/*, /api/feed.xml, mail
probe devices ── signed reports ──> admin-only results and alerts
```

- **The Worker alone decides the public page.** It runs the checks named in the `CHECKS` variable and connects to every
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

From `status/`, after `bun install` at the repository root, the local demo:

```sh
bun run build
node --import ./test/sockets.ts tools/demo-seed.mjs > seed.sql
npx wrangler d1 execute paperboat-status-dev --config wrangler.local.jsonc --local --file lib/schema.sql
npx wrangler d1 execute paperboat-status-dev --config wrangler.local.jsonc --local --file seed.sql
npx wrangler dev --config wrangler.local.jsonc --test-scheduled
node tools/demo-serve.mjs                       # in a second terminal: the page on port 4330
```

Trigger the cron with `GET /cdn-cgi/handler/scheduled`. `wrangler.staging.jsonc` is the same Worker with the staging
catalog. Workers Builds deploys from git. The first deploy, and any change of secrets or variables, is
`tools/deploy.sh`, which needs Cloudflare and mail credentials kept outside the repository.

## Test it

```sh
bun run test      # the rules, the Worker and the Statuspage API shape
bun run check     # types of the Worker and the page
bun run format:check
```

`test/check-page.mjs` and `test/check-problems.mjs` open the pages in a real browser; CI runs them, and each says at its
top how. `tools/drill.py` stops and starts a staging stack and records what the page showed.

## Settings

The build has none. The Worker's bindings and cron are in `wrangler.jsonc`, whose header lists every secret and
variable. `tools/deploy.sh` reads them from files outside the repository and says which at its top. The components and
their units are in `config/components.ts`.

## Layout

| Path | What |
|---|---|
| `lib/` | the Worker: entry (`worker.ts`), schema (`schema.sql`), rules, checks, storage, mail and APIs |
| `config/` | components, units and who decides each |
| `src/` | the page (Astro), using [`../brand`](../brand/README.md) |
| `public/` | favicons, links into `../brand/public/` |
| `test/` | tests, browser checks and recorded fixtures |
| `tools/` | deploy, drill, local demo, and the watcher of the service (`alive.py`) |
| `wrangler*.jsonc` | the Worker: production, local demo, staging |

## Licence

MIT, see [LICENSE](../LICENSE).
