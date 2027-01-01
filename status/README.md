# Status page

Public status for Paperboat, built to never show a wrong status.

| Part | What | Deploys |
|---|---|---|
| `worker.ts`, `lib/` | one Cloudflare Worker `paperboat-status`: static assets (the Astro build in `dist/`), the `/api/*` routes (probe ingest, state, incidents, RSS, subscribe), the D1 binding and the once-a-minute cron that decides every unit (`lib/decide.ts` is the state machine) | Workers Builds from git (root `status/`); `deploy.sh` for the first deploy, secrets and vars |
| `src/` | the page: Astro, static, light only, importing the shared `../brand` package (tokens, fonts, base styles, mark and lockup, favicons) | with the Worker |
| `config/components.ts` | the components and their units, and the one vantage that decides each (`cloudflare` for the public ones, `device` for the `admin` ones). The Relays and Tunnels components list no fixed units: one unit per managed node comes from the server's inventory (`GET /v1/operations/status/nodes`, `PAPERBOAT_STATUS_NODES_TOKEN`; `lib/nodes.ts`), so a node enrolled or removed in the admin panel appears or disappears by itself. The Worker connects to each node; the probe device fetches the same list from the Worker (`/api/probe/nodes`, signed) and runs the full check of each node (`status_report.py`: `nodes_url`, `edge_check_url`) | with the Worker |
| `../tools/probe/status_report.py`, `status_run.py` | the probe: user-path checks, own-internet check, signed report; `canary.py` runs it on the probe device (`tools/probe/device`), `deploy/paperboat-status-probe.timer` on the database-test host | on the probe device |
| `../admin/app/(panel)/status` | admin Status section, through `admin/lib/server/status-provider.ts` (the one seam to swap for a hosted provider); optional | with the admin panel |
| `drill.py`, `drill-results/` | stop/start drill against a staging stack and its results | manual |

## Rules (`lib/decide.ts` and its tests are the one implementation)
**The public page is decided by the Worker alone**, as other companies' status pages are: the Worker's own outside checks (vantage `cloudflare`, every minute). The probe device never feeds a public unit and never moves a public rule; its results go to the admin view and to our alerts only. One vantage decides each unit (`vantage` in `config/components.ts`), so there are no witnesses to wait for.
1. A unit is red (major) after 3 failed checks in a row (`FAIL_RUN`).
2. The Worker checks its own internet first (`NET_CHECK_URL`) and again after any failure in a run; if that fails, it sends a heartbeat and no results, so a drop on our side never reads as an outage.
3. A bad unit is green again only after 5 passes in a row (`PASS_RUN`).
4. Degraded: 3 checks in a row slower than the unit's threshold, or a bad unit recovering; a component with some but not all units red.
5a. A unit with no decision yet (a node just enrolled) is "new" ("Collecting data"): its own row, ignored by its component, never the page-wide "Status data delayed"; after 30 minutes without a decision it is delayed (`NEW_MS` in `lib/store.ts`).
5. No result for 3 minutes: "Status data delayed", never green. The page shows "Unknown" when its fetch fails.
6. Incidents and maintenance are written by an operator in the admin panel; subscribers get email over SMTP (`MAIL_HOST` on port 465, `MAIL_USER`, `MAIL_KEY`, `MAIL_FROM`, and `MAIL_IDEMPOTENCY_HEADER` when the mail service has a header that drops repeats). Publishing answers at once: the mails are stored with the update (`mail_queue`), and the cron sends 20 a minute, each person once. While the mail server is away or refuses the sign-in or the sender, all of them wait and it is one problem; any other failure is tried again for about 20 hours (a daily limit is over by then), and nothing older than a day is sent; `/api/feed.xml` is RSS.
7. Probe writes are HMAC-signed per vantage point (`x-status-signature` over `vantage\nts\nbody`, 2 minute skew); admin calls need the bearer token.
8. 90-day bars come from per-minute counts of component and region states (`uptime_day`), announced maintenance minutes excluded (admin components are not counted). A region gone from the inventory leaves the page at once; its counts are deleted 14 days after its last one.
8a. **Maintenance mode.** When the `api_read` check is answered with 503 `maintenance`, the Worker opens a window by itself for the API, the relays, the edges and the console, with the server's text and expected end, unless an announced window covers the API. It closes when the check passes; if the server falls silent it lasts until the expected end, or one hour. These minutes count as downtime.
9. **What the Worker checks (the public units):** the `CHECKS` secret (`[{unit,url,expect?,redirect?}]`, outside the repo) must list `api_health`, `api_read`, `console_load`, `release_meta` (the download host's TUF metadata) and `website_home`: plain HTTPS fetches. Every managed node (server inventory, `lib/nodes.ts`) is checked by `lib/probe.ts` (`cloudflare:sockets`), four at a time, with the internet re-checked after any failure. **Edges:** with `EDGE_CHECK_URL` (+ `EDGE_EXPECT`, the same values as the device's `edge_check_url`/`edge_expect`) the Worker connects to the edge's own address on 443, upgrades to TLS with `startTls({expectedServerHostname: <the served name>})` (SNI and a public-CA certificate check for that name, like the device's `curl --resolve`) and sends `GET <path>`: the edge is up when it answers 2xx holding `EDGE_EXPECT` (the public edge row then means "serves its public name on 443", not "its carrier port accepts"; remove the variables to go back to the TCP connect); without `EDGE_CHECK_URL` it is a TCP connect. **Relays: TCP connect only, on purpose.** A relay serves a private self-signed certificate whose identity is the key pinned by the signed relay set (`relay/selfhost/certificate.go`, `relay/nodetls/client.go`: clients skip CA validation and check the pin). A Worker's `connect()` validates the server certificate with no way to skip validation, add a CA or pin a key: the only TLS controls are `secureTransport`/`startTls()` ([Workers TCP sockets](https://developers.cloudflare.com/workers/runtime-apis/tcp-sockets/)) and `TlsOptions` holds only `expectedServerHostname` ([@cloudflare/workers-types](https://www.npmjs.com/package/@cloudflare/workers-types)), so a handshake with a relay would fail validation whatever its health, and the check could not tell a healthy relay from a broken one. The relay's `401 relay authorization required` is therefore checked by the probe device (admin-only `device:relay:<id>`), and the public relay row says what any outside client can see: the port answers. (Not tried against a live Workers runtime: workerd refuses loopback and private destinations and this host's public port is closed, so the verdict rests on the documentation and the type definitions.)
10. The public page has one row per service per region, never one per host: a component backed by region infrastructure (Relays, Tunnels: edges) shows one row per region (`<component>:region:<region id>`) with its own bars, uptime and state, worst-of-hosts like a component (`lib/store.ts` `together`); a region not yet renamed in the admin panel shows its id made readable (`lib/nodes.ts` `regionName`). The checks of a component are not shown on the page; they stay in the admin view. Every host's own unit (`relay:<id>`, `edge:<id>`) stays in `admin.hosts` and `admin.evidence`.
11. **The probe devices' units are admin-only** (`admin: true` components `device_services`, `device_relays`, `device_edges`; `tools/probe/device`). **Any number of devices** can be installed, and each one runs every check exactly as a single one would: a device is a name in the `PROBE_KEYS` secret (letters and digits; `status/deploy.sh` builds it from one `probe-<name>.key` file per device) and `"@device"` in `config/components.ts` becomes one set of units per device (`<name>:exec`, `<name>:relay:<id>`, ...; `lib/nodes.ts` `withNodes`, the list kept in D1 by `refreshDevices` each minute), fed by the check names that device reports. Nothing is combined or voted across devices: each device's units, last report and alerts stand alone in the admin panel (one "Probe device <name>" section each), and a state alert names the device. Removing a device is deleting its key file and running `status/deploy.sh` again: its units, its unit states and its heartbeat leave the admin view within a minute (its report rows are pruned within the hour; an alert that was red when it went stays the last line of its unit until it ages out of the log). The units of one device are: sign-in start and signed-in read, exec, ssh, send, ENV delivery, temporary tunnels (the browser canary), the public tunnel, and the full check of every node (`device:relay:<id>` pinned to the key its signed relay set names, `device:edge:<id>` by the edge's own address, with the carrier-tunnel check). They are decided by the same rules from the device alone, listed in `admin.checks` (the admin panel's "Probe device checks") and never appear in `public`, the Statuspage API, the RSS feed or an incident's component list. A silent device makes only its own units "delayed" (and the others' untouched).

## Problems: what is wrong with our own production, seen from outside
Our tooling only: nothing of it is in the product or in what self-hosters install. The server watches its own installation and
machines (disks, memory, backups, certificates, stuck work) and our error tracker, and mails that itself; this Worker watches what
the server cannot say about itself or does not know. Every source reports here, the cron turns the reports into problems once a
minute, and the list is shown in our admin panel (**Overview**, tab **Problems**) beside the server's own and, for when the server
or the panel is down, at `/problems` on this site behind Cloudflare Access.

`lib/problems.ts` holds the rules as pure functions; its `RULES` table is the one place that says what is mailed:
`now` (a site or a whole region down) is mailed after about a minute, `today` is in one mail at 08:00 IST and only when something
new is open, `later` is on the page only. Things that start together are one mail, there is at most one `now` mail in ten minutes,
a problem is never mailed twice, and an operator can mute one until it is over. Solved problems are not mailed. The failed mail of
a provider outage is tried again every minute.

| Source | How it reports | Silent after |
|---|---|---|
| Edges and relays | the outside checks above, on the node list this Worker fetches (`GET /v1/operations/status/nodes`). Up to 15 are asked each minute: all while they fit, else one of each role per region, two more of a region before it is called down, and those the server has not heard from | 3 min |
| The site | the outside checks above | 3 min |
| GitHub | its webhook, `POST /api/github` (`X-Hub-Signature-256`): `issues` and `workflow_run` of the main branch | 30 h |
| Deploys | `deploy/release.py` and `gated-deploy.py` post the outcome with the key `deploy` | never |
| Probe devices, if any | `POST /api/probe` and its canary's alert lines, `POST /api/probe/alert` (≤20 lines, 120 new lines an hour, stored once by `(vantage, id)`) | 3 min |

A signed post that is refused (wrong key, wrong clock, unknown name) is listed on the page and never mailed, because anyone can send
one (a refused `deploy` report is also in the deploy's own terminal).

`GET /api/alerts?after=<seq>&limit=<n>` (bearer `ALERTS_TOKEN`; no such route without it) is what `tools/probe/alerts_relay.py` reads to wake an agent: one line for each
opened or solved problem of `now` or `today`, newest 1000 rows and 30 days. A line is our own key, the source, the level and the link, never a title or a probe's text: strangers can
write those. GitHub's problems are not in it; the relay reads the issues our own CI opens.

**When this Worker is dead or out of its daily quota**, `.github/workflows/status-alive.yml` notices: once an hour it reads `page.updated_at` of `/api/v2/status.json` and keeps one GitHub
issue open while that is older than an hour or missing (`tools/status_alive.py`). It is on where the repository variable `STATUS_URL` is set.

**Prove a mail** (one real mail of each kind, nothing has to break): with the environment of `cloudflare.env`,
```sh
npx wrangler d1 execute paperboat-status --remote --command "INSERT OR REPLACE INTO sources (id, seen, state) VALUES ('drill', 0, json_object('until', (unixepoch() + 600) * 1000,
  'problems', json('[{\"title\":\"Test: the site is down\",\"detail\":\"Test.\",\"level\":\"now\"},{\"title\":\"Test: tests fail on main\",\"detail\":\"Test.\",\"level\":\"today\"}]'))); DELETE FROM kv WHERE k = 'mailed_morning'"
```
Within two minutes there is one `now` mail and one morning mail; ten minutes later both problems are under "Fixed today". The rules that open each kind of problem are proven by `test/problems.test.ts`.

## Limits
Free plan: 100,000 requests, 100,000 written and 5 million read rows a day; 10 ms of CPU time, 50 outside connections and 50 database calls a run. A source keeps only its latest
state (`sources`, one row each), the rows above are read by key, and a quiet cron minute is 8 database calls: most of a run's CPU time goes to those calls, so reads and writes go in batches
(`test/hub.test.ts` counts them).

## Public API (Atlassian Statuspage v2)
**`/api/v2/summary.json` is the API**: components, unresolved incidents, upcoming maintenance and the overall status in one response, the same JSON as githubstatus.com or cloudflarestatus.com, so tools that read those read this page unchanged. `/api/feed.xml` is RSS for feed readers. The other seven v2 endpoints (`status`, `components`, `incidents`, `incidents/unresolved`, `scheduled-maintenances`, `scheduled-maintenances/upcoming`, `scheduled-maintenances/active`, all `.json`) are subsets of summary.json, served for tools that expect the Statuspage API. Read-only, no auth, `Access-Control-Allow-Origin: *`, `Cache-Control: public, max-age=15`; `OPTIONS` answers 204, other methods 405. Linked from the page: footer "API", `src/pages/how/`.

`/api/page` is internal: the page's own data (it carries the 90-day bars, which summary.json does not) and the only thing the page and `drill.py` fetch. It is not documented to users and may change with the page.

Mapping: our components, incidents and maintenance windows; a component with regions is a Statuspage group and its regions are its components (`group_id`). Component `status`: operational, degraded -> `degraded_performance`, major -> `major_outage`, in a maintenance window -> `under_maintenance`; no data yet -> `degraded_performance` (never operational); a component still "collecting data" is left out. `partial_outage` is never sent. Indicator: any major component -> `major` (all of them -> `critical`); any degraded component or an open incident -> `minor`; an active window and nothing else -> `maintenance`. Incident `impact` is stored (`incidents.impact`): `major` once an affected component was a major outage while the incident was open, else `minor`; it survives the resolve. Maintenance `status` follows the clock: scheduled, in_progress, completed. Ids are our own opaque strings; a maintenance window's `shortlink` is the page origin. Like Statuspage it always answers the last known state, and tools judge its age from `page.updated_at` (the last decision; older than 3 minutes is stale, rule 5); only no data at all (nothing decided yet) is a `503 {"error":"status data delayed"}`. `shortlink` of an incident is `/incidents/<id>`, its own page (`src/pages/incidents`, served by `incidentPage` in `lib/api.ts`: the shell fills itself from `/api/page`; 404 for an unknown id).

`test/statuspage.test.ts` compares every endpoint key for key (names, order, JSON types) with `test/fixtures/statuspage-recorded.json`, recorded from the live githubstatus.com and cloudflarestatus.com responses; re-record when Statuspage changes its shape.

## Local run
`bun install && bun run test`; `bun run check` type-checks the Worker and the page. `wrangler dev --config dev/wrangler.staging.jsonc --local --test-scheduled` runs the staging catalog (trigger the cron with `GET /cdn-cgi/handler/scheduled`); `dev/seed.mjs` fills a demo database and `node dev/serve.mjs` serves `dist/` against it.
