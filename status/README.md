# Status page

Public status for Paperboat, built to never show a wrong status.

| Part | What | Deploys |
|---|---|---|
| `worker.ts`, `lib/` | one Cloudflare Worker `paperboat-status`: static assets (the Astro build in `dist/`), the `/api/*` routes (probe ingest, state, incidents, RSS, subscribe), the D1 binding and the once-a-minute cron that decides every unit (`lib/decide.ts` is the state machine) | Workers Builds from git (root `status/`); `deploy.sh` for the first deploy, secrets and vars |
| `src/` | the page: Astro, static, light only, importing the shared `../brand` package (tokens, fonts, base styles, mark and lockup, favicons) | with the Worker |
| `config/components.ts` | the fixed components and their units, and which vantage points report each. The Relays and Edges components list no nodes: one unit per managed node comes from the server's inventory (`GET /v1/operations/status/nodes`, `PAPERBOAT_STATUS_NODES_TOKEN`; `lib/nodes.ts`), so a node enrolled or removed in the admin panel appears or disappears by itself. The probe hosts fetch the same list from the Worker (`/api/probe/nodes`, signed) and check each node (`status_report.py`: `nodes_url`, `edge_check_url`) | with the Worker |
| `../tools/probe/status_report.py`, `status_run.py` | the probe: user-path checks, own-internet check, signed report; `canary.py` calls it on build-host, `deploy/paperboat-status-probe.timer` runs it on database-test-host | on the probe hosts |
| `../admin/app/(panel)/status` | admin Status section, through `admin/lib/server/status-provider.ts` (the one seam to swap for a hosted provider); optional | with the admin panel |
| `drill.py`, `drill-results/` | stop/start drill against a staging stack and its results | manual |

## Rules (user rules; `lib/decide.ts` and its tests are the one implementation)
1. A unit is red (major) only when two independent vantage points each fail 3 checks in a row.
2. A probe host checks its own internet first (and again after any failure); if that fails it sends a heartbeat and no results.
3. A bad unit is green again only after 5 passes in a row on two vantage points (one if only one reports).
4. Degraded: two vantage points slow (over the unit's threshold) or failing less than red; a component with some but not all units red.
5a. A unit with no decision yet (a node just enrolled) is "new" ("Collecting data"): its own row, ignored by its component, never the page-wide "Status data delayed"; after 30 minutes without a decision it is delayed (`NEW_MS` in `lib/store.ts`).
5. No result from any vantage point for 3 minutes: "Status data delayed", never green. The page shows "Unknown" when its fetch fails.
6. Incidents and maintenance are written by an operator in the admin panel; subscribers get email through the Resend-style mail API; `/api/feed.xml` is RSS.
7. Probe writes are HMAC-signed per vantage point (`x-status-signature` over `vantage\nts\nbody`, 2 minute skew); admin calls need the bearer token.
8. 90-day bars come from per-minute counts of component states (`uptime_day`), maintenance minutes excluded.
9. The probes run only on the managed nodes vantage-b (mumbai, `regions` in `config/components.ts`) and one `region:<region id>` per other region the server's inventory lists (signing key `probe-region:<id>.key`; accepted only for a listed region). `"@regions"` in a unit's vantage list expands to every host probe (`lib/nodes.ts` `withNodes`). Previews is fed by each node canary's `browser_status_preview` step (a fresh preview the console lists as Live; the node's `steps` config maps it to the unit `previews`, `tools/probe/canary.py` `fresh_browser_steps` posts the newest browser run with every access run). A service that is not a node (API, console, sign-in, ...) is judged by all node probes, two of three agreeing is red; a managed node is judged only by the probes in the other regions, never by its own (its results are stored, they still feed the canary alerts): both other regions agreeing is red, one is degraded at most, a silent probe never makes anything red. The Cloudflare Worker's own vantage stays a voter on the units that list it.

## Canary alerts
The node probes' canary posts its alert and recovery lines to `POST /api/probe/alert` (`lib/alerts.ts`): signed exactly like a report (same vantage key, 2 minute skew), ≤20 lines and ≤8 KB per post, one line `{id, kind: red|recovered, step, text ≤300, at}`. A line is stored once by `(vantage, id)`, one mail per post goes to the secret `ALERT_MAIL_TO` through the `MAIL_*` provider, a vantage may add 120 lines an hour (429 + `Retry-After`), a bad line is `rejected` by itself. `GET /api/alerts?after=<seq>&limit=<n>` with `ALERTS_TOKEN` (its own read-only secret; the route does not exist without it) returns the log, newest 1000 rows within 30 days, for the relay that forwards them to the coordinator thread.

## Public API (Atlassian Statuspage v2)
**`/api/v2/summary.json` is the API**: components, unresolved incidents, upcoming maintenance and the overall status in one response, the same JSON as githubstatus.com or cloudflarestatus.com, so tools that read those read this page unchanged. `/api/feed.xml` is RSS for feed readers. The other seven v2 endpoints (`status`, `components`, `incidents`, `incidents/unresolved`, `scheduled-maintenances`, `scheduled-maintenances/upcoming`, `scheduled-maintenances/active`, all `.json`) are subsets of summary.json, served for tools that expect the Statuspage API. Read-only, no auth, `Access-Control-Allow-Origin: *`, `Cache-Control: public, max-age=15`; `OPTIONS` answers 204, other methods 405. Linked from the page: footer "API", `src/pages/how/`.

`/api/page` is internal: the page's own data (it carries the 90-day bars, which summary.json does not) and the only thing the page and `drill.py` fetch. It is not documented to users and may change with the page.

Mapping: our components, incidents and maintenance windows. Component `status`: operational, degraded -> `degraded_performance`, major -> `major_outage`, in a maintenance window -> `under_maintenance`; no data yet -> `degraded_performance` (never operational); a component still "collecting data" is left out. `partial_outage` is never sent. Indicator: any major component -> `major` (all of them -> `critical`); any degraded component or an open incident -> `minor`; an active window and nothing else -> `maintenance`. Incident `impact` is stored (`incidents.impact`): `major` once an affected component was a major outage while the incident was open, else `minor`; it survives the resolve. Maintenance `status` follows the clock: scheduled, in_progress, completed. Ids are our own opaque strings; a maintenance window's `shortlink` is the page origin. Like Statuspage it always answers the last known state, and tools judge its age from `page.updated_at` (the last decision; older than 3 minutes is stale, rule 5); only no data at all (nothing decided yet) is a `503 {"error":"status data delayed"}`. `shortlink` of an incident is `/incidents/<id>`, its own page (`src/pages/incidents`, served by `incidentPage` in `lib/api.ts`: the shell fills itself from `/api/page`; 404 for an unknown id).

`test/statuspage.test.ts` compares every endpoint key for key (names, order, JSON types) with `test/fixtures/statuspage-recorded.json`, recorded from the live githubstatus.com and cloudflarestatus.com responses; re-record when Statuspage changes its shape.

## Local run
`bun install && bun run test`; `bun run check` type-checks the Worker and the page. `wrangler dev --config dev/wrangler.staging.jsonc --local --test-scheduled` runs the staging catalog (trigger the cron with `GET /cdn-cgi/handler/scheduled`); `dev/seed.mjs` fills a demo database and `node dev/serve.mjs` serves `dist/` against it.
