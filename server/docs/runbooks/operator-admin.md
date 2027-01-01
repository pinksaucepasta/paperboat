# Operator backend

Paperboat operators use the server's `/v1/admin` APIs, or the `admin/` web
panel (a separate Next.js app on its own origin that relays these APIs). Operator accounts and sessions are stored separately from
customer accounts and WorkOS. Team roles and customer sessions do not grant
operator access.

## Staff permissions and authentication

| Role | Permissions |
| --- | --- |
| support | Account/team/workspace status and PB support-reference evidence |
| billing | Support permissions, pricing/policy inspection and billing recovery |
| operations | Infrastructure/runtime/reporting status, relay/tunnel operations and control recovery |
| admin | All operator APIs, account/team suspensions, pricing/policy changes, key and release trust operations |

Set `PAPERBOAT_OPERATOR_EMAIL` to the first operator's email in the server
environment. `paperboat-server admin operator-setup-token` (in the server's
container, with its own settings; `PAPERBOAT_ADMIN_ORIGIN` or `PAPERBOAT_DOMAIN`
says where the panel is) prints that operator's link. Its token follows from the
server's encryption key, so knowing the email is not enough, and no request says
whether an email is an operator's or whether the first setup is still open. The
page sends `{"email":"...","token":"...","password":"...","name":"..."}` to
`POST /v1/operator/setup` once; afterwards `{"email":"...","password":"..."}` goes to
`POST /v1/operator/login`, which answers an unknown email like a wrong password.
The first setup is permanently consumed in the database, including across
restarts and configuration changes. The password is stored as an Argon2id hash.

Sign-in sets a separate HTTP-only operator cookie and returns a CSRF token.
Send that cookie and `X-CSRF-Token` for mutating `/v1/admin` requests.
`GET /v1/operator/me` checks the operator session; `POST /v1/operator/logout`
revokes it. Operator sessions last eight hours. Five failed passwords (or
second-factor codes, together) lock an account for fifteen minutes and end its
pending sessions.

On a server with its own accounts (no `server/ee`) an admin is a person of that server and signs in to the admin panel with
the same password and second factor. `paperboat-server admin link` prints a one-time link for the first admin, and later one
for an admin who is locked out: it works for an hour, from any address, and `-reset-second-factor` also removes the second
factor. Such a server has no setup token. An admin needs an authenticator there too: an account without one
sets it up at its next sign-in, to the panel or to the console.

### Second factor (required)

The password step alone gives only a pending session (15 minutes) that the API
refuses everywhere except the MFA routes; `login` and `setup` answer
`"mfa": "enroll"` or `"verify"`. Every operator must use an authenticator app
(RFC 6238 TOTP: 30-second steps, 6 digits, SHA-1, one step of clock skew).

- First sign-in: `POST /v1/operator/mfa/enroll` returns the key and an
  `otpauth://` URI; `POST /v1/operator/mfa/enroll/confirm` with `{"code":"…"}`
  confirms it, returns ten single-use recovery codes (shown once; only SHA-256
  hashes are stored) and completes the session.
- Later sign-ins: `POST /v1/operator/mfa/verify` with a TOTP code or an unused
  recovery code. A code works once (a replayed step is refused).
- Either answer carries a new cookie and a new `csrf_token`: the pending session's stop working.
- `POST /v1/operator/mfa/recovery-codes` with a fresh TOTP code (from a complete
  session) replaces the recovery codes; the old ones stop working.
- `POST /v1/operator/password` changes your own password (present password and a fresh
  code). `POST /v1/operator/mfa/replace` and `.../replace/confirm` move you to another
  authenticator: the present one works until a code of the next was entered. Both end
  your other sessions. In the panel: Settings, My sign-in.
- The TOTP secret is encrypted with `PAPERBOAT_ENCRYPTION_KEY`; without a key the
  MFA routes answer `mfa_unavailable` and nobody can finish signing in.
- Every enrolment, sign-in, failure, recovery-code use and replacement is in the audit
  log (`operator.authenticator_added`, `operator.signed_in`, `operator.recovery_code_used`, …).
- Lost authenticator and no recovery codes: an operator cannot recover
  themselves. With database access, delete the operator's `operator_totp` row
  (`DELETE FROM paperboat.operator_totp WHERE operator_id = '…'`); the next
  password sign-in enrols a new authenticator. Do this only after confirming the
  person out of band.

### Managing operators (admin only)

The panel's Settings, Operators tab (and these routes) let an admin run the staff list. Every write is in the audit
log (`operator.invited`, `operator.disabled`, …) and needs the usual `Operator-Target`,
`Operator-Reason` and `Idempotency-Key` headers.

- `GET /v1/admin/operators` lists operators with role, status, whether an authenticator is enrolled, whether
  setup is still pending and how many sessions are live. `GET /v1/admin/operators/{id}/sessions` lists one
  operator's live sessions.
- `POST /v1/admin/operators` (target `operators`, body `{"email","role"}`) creates an operator with no
  password and returns a single-use setup token valid for 72 hours, **once**. Give it to the person out of
  band; the panel makes it a link. They open it, enter their name and a password (`POST /v1/operator/setup` with
  `token`), then enrol an authenticator. `POST /v1/operator/name` changes the name later. The receipt does not keep the token: if it is lost, invite the same email again
  with a new Idempotency-Key and a fresh token replaces the old one.
- `POST /v1/admin/operators/{id}/disable` ends all the operator's sessions at once and blocks every sign-in;
  `…/enable` allows sign-in again (old sessions stay ended). You cannot disable yourself or the last active admin.
- `POST /v1/admin/operators/{id}/mfa-reset` deletes the operator's authenticator and recovery codes, clears any lockout and ends
  their sessions; their next password sign-in enrols a new authenticator. Use it only after confirming the
  person out of band. You cannot reset your own.
- `POST /v1/admin/operators/{id}/sessions/revoke` with `{"session_id":"<id from the list>"}` or `"all"`.
  You cannot revoke your own (sign out).

## Reads and status

Lists answer `items`; use `limit` (1–200, default 50) and `cursor` (the last page's `next_cursor`). They are newest first, and hide what
is gone (deleted accounts and teams, removed machines and servers, ended blocks) unless `state` asks for it. Every list page
also carries `total` (rows matching the filters, capped at 100000 with `total_capped: true`).

- `/v1/admin/search?q=` (every role): the records an e-mail, name, ID, tunnel address, support reference, IP address or
  Stripe customer leads to, of the kinds the role may open. IP addresses are for admins; they find who signed in from
  one lately (sign-ins older than the packed part of the audit log are on the user's page, under `/ips`).
- `/v1/admin/accounts` (support, billing) with `q`, `state=active|banned|deleted`, `plan=free|pro`: plan, machines, last seen.
  `/{account_id}`: the plan with its Stripe customer, teams and open abuse reports. `/{account_id}/sessions` (admin): where
  they are signed in; `POST …/sessions/revoke` with `session_id` ends one, without it every one, tokens and recipes too.
- `/v1/admin/teams` (support, billing) with `q`, `state`; `/{team_id}` and `/{team_id}/members`.
- `/v1/admin/machines` and `/{machine_id}` (support, billing, operations), last seen first, with `q`, `account`, `team`,
  `state=online|offline|removed`, `platform`, `version`, `update=failed`. No workspace paths or file contents.
- `/v1/admin/tunnels?account=|team=|machine=` (operations): one customer's or machine's tunnels.
- `/v1/admin/blocks` (operations: addresses; admin: networks too) with `q`, `state=ended`: everything shut out now.
- `/v1/admin/regions` and `/nodes?region=` (operations): our regions with servers, machines, traffic since the first of the
  month (UTC) and load, and a region's nodes; the edge and the relay on one server share `endpoint_host`.
- `/v1/admin/selfhost/servers` (operations) and `/{server_id}` (changes: admin): the nodes for everyone, with their switches, ports and
  version; `POST /v1/admin/selfhost/joins` makes the install command of a new one. A customer's are under `/v1/admin/accounts/{id}/servers` and
  `/v1/admin/teams/{id}/servers`, and opening them is recorded.
- `/v1/admin/audit` (admin): the whole audit log, newest first, in the shape the customers' logs have
  (docs/teams-business.md) plus the operator's `note`. Filters `by=staff`, `actor` (id, token or email), `action`
  (comma-separated; `machine` is every `machine.…`), `about` (an account, team, machine, or anything an event names),
  `result`, `since`, `until` (RFC 3339); paged by `cursor`. `/v1/admin/audit/export` takes the
  same filters and `format=csv|jsonl`. `customer_record.opened` is left out unless `action` asks for it.
- `/v1/admin/analytics/site` and `/console`, both with `?days=7|30|90` (admin): product
  analytics, aggregates only. With a PostHog project set under Settings, Server
  (a personal key with `query:read` only) the server reads them from PostHog's
  Query API, cached for ten minutes. Without one, `/console` has the server's
  own counters (`product_usage_days`, one row per person, UTC day and feature,
  written every 30 seconds, cached for five minutes, pruned after
  `retention.product_usage`, 200 days) and `/site` answers
  `analytics_not_configured`: only PostHog has the website's visits. The
  counters stop within 30 seconds while a PostHog project is set to be read, also
  when it is down or its key is refused. When it is removed they start again and
  catch up from the audit log as far as that is kept; visits to the console and
  terminal, exec, transfer and ssh use of that time are not in it.
- `/v1/admin/infrastructure/capacity` (operations): every edge, relay and control-plane
  server with CPU (now and a five minute average), memory, connections, version,
  last heartbeat, location, and bytes today and this month (UTC) against the
  per-node monthly allowance (`node_capacity.monthly_traffic_bytes`, default 20 TB;
  an edge counts bytes in plus out, so a proxied download counts twice). Warnings:
  edge sustained CPU at or above `edge_cpu_warn_percent` (50), relay memory at or
  above `relay_rss_warn_bytes` (1 GiB), month traffic at or above
  `traffic_warn_fraction` (80%) of the allowance, and a stale heartbeat. Edges and
  relays report this in their heartbeat; **deploy the server before the edges and
  relays**, since an older server rejects the new field. Day totals live in
  `node_capacity_daily` and are pruned after `retention.node_capacity_daily` (90
  days).
- `/v1/admin/fleet/versions` and `/rollouts` (admin, operations): who runs what. Versions counts
  machines, users and teams per pb version and OS (the version each machine reports in its heartbeat), the oldest
  version still online and the update failure reasons machines report. Rollouts takes each published pb release from
  `release_target_hashes` (newest version first) and counts updated, still older, failed or rolled back, and older machines last seen
  before the rollout began (offline for the whole window, so they could not have updated); its chart reads
  `fleet_version_daily`, one row per day, OS and version, rewritten every 10 minutes and pruned after
  `retention.fleet_daily` (400 days). The machines themselves: `/v1/admin/machines?version=` and `?update=failed`.
- `/v1/admin/billing/workspace-operations?state=&workspace=` (billing): payment actions, to finish the uncertain ones.
- `/v1/admin/control-operations?state=` (operations): jobs, to retry the dead ones.
- `/v1/admin/transactional-mails` and `POST /{mail_id}/redrive`: mail that stayed undelivered after 8 attempts or 23 h (invitations, deletion confirmations). Redrive puts one back in the queue with fresh attempts; a sent mail is refused.
- `/v1/admin/status`: backend readiness, observed subsystem state, provider
  configuration booleans and a small allowlist of deployment settings. Configured
  providers are not claimed live; readiness is not an external provider probe.
- `/v1/admin/overview`: how many users, teams and machines there are, the traffic of this month, the current release and the
  failed payments; each role gets only the parts it may read elsewhere.
- `/v1/admin/support`: the errors customers were shown in the last seven days, newest first; `?account=` one account's,
  `?q=` by a whole support reference or request id, `?related=` those around one reference (same request or operation, or
  the same person within ten minutes).
- `/v1/admin/sentry/issues`: the issues of the error tracker (anything that serves the Sentry web API), only when it is configured: title, ids, counts,
  times and a link. `/v1/admin/sentry/slow-requests` lists the recorded requests and pages with their typical time and the time one in
  twenty is over, and `/v1/admin/sentry/logs?q=&part=&level=&hours=` the programs' log lines (both GlitchTip only; another tracker gives an empty list). `/v1/admin/sentry/issues/{project}/{issue_id}` (one issue and its latest event) and
  `/v1/admin/sentry/events/{event_id}` (one event, as a support record names it) add the error's type and value, up to 50
  stack frames, Paperboat's own tags, release, environment and up to 30 breadcrumbs; never requests, headers, cookies,
  users, addresses or contexts. Only the configured projects are read. Set `PAPERBOAT_SENTRY_API_BASE_URL` (its HTTPS origin), `PAPERBOAT_SENTRY_ORGANIZATION`,
  `PAPERBOAT_SENTRY_PROJECTS` (one to eight slugs, separated by commas) and `PAPERBOAT_SENTRY_API_TOKEN_FILE` together; the
  token needs to read those projects only.
- `/v1/admin/support/{reference}?owner_id=...`: one PB reference, optional exact
  account filter, bounded timelines grouped by owner and Sentry deep links.

What an operator does is one event, written by the action in its own transaction, with who, what, the reason and what
changed; nothing is recorded for looking at lists and pages. Two things the HTTP boundary records itself: a change that
was refused (`result: denied`, the error's code as the reason), and `customer_record.opened`, once an hour per operator
and customer, before a customer's record is shown. If that cannot be written, the answer is
`operator_audit_unavailable` and nothing is shown. Responses are `Cache-Control: no-store` and bounded to 2 MiB; no
request bodies, provider errors, tokens, keys, terminal or file contents or ENV values enter these views.

## Mutations and retries

Every operator mutation requires session/Origin/CSRF checks plus:

- `Operator-Target`: exact resource ID from the path. Product updates use product
  code; global billing policy uses `billing-policy`.
- `Operator-Reason`: why, in plain words, up to 500 characters, percent-encoded. Required for what takes something
  from someone or gives them something (ban, block, pause, drain, grant, …), optional otherwise. For a ban, a block and
  a pause it is what the customer is sent; the body's `note` is then for Paperboat only.
- `Idempotency-Key`: a stable 8–128 character opaque token for the logical change. Retain it when
  retrying an interrupted/uncertain request; do not change the request body.
- The current resource `revision`/`version` where required. Fetch it first;
  stale updates return a conflict and require reviewing current state.

Account ban/unban revokes existing customer credentials on ban and never
resurrects them on unban. Operator identities are separate, so banning a
customer account does not change an operator account.
`POST /v1/admin/accounts/{id}/sessions/revoke` (body `{"revision":<account version>}`) ends the same
credentials (browser sessions and access grants, CLI sessions and tokens, API tokens, device grants,
machine access sessions) without suspending: use it when an account may be compromised but the
customer should simply sign in again. Hosts are woken, so open SSH sessions end within seconds.

Plan grants (support comps): `POST /v1/admin/billing/workspaces/{workspace_id}/grant` with target `personal:<account>`
or `team:<team>` and `{"revision","product_code","days"[,"quantity"]}` (days 1 to 366; seats 1 to 128 for a team plan) gives
the workspace an active plan with no Stripe subscription; `.../revoke` ends it. The grant is the workspace's own
subscription row, so the plan limits, team entitlement and bandwidth allowance follow the product like a paid plan, it ends
by itself at `expires_at`, and the Stripe webhook never touches it (it matches workspaces by their Stripe ids). A grant
is refused (409) while the workspace has a live Stripe subscription or a checkout in flight; a later paid checkout replaces it.
While a grant runs (`grant_until`), a Stripe event for the workspace is applied only if its subscription is live and paid
(active, read from Stripe at the time, not from the event), so a retried or replayed event of any age for an old
subscription cannot overwrite the grant.
Revoke only ends a grant; a paid plan is cancelled in Stripe. The audit event records product, days and seats.

Entitlements (extra bandwidth and limit overrides): `GET /v1/admin/billing/workspaces/{workspace_id}/entitlements` reads the
workspace's bandwidth (plan allowance, granted bytes, usage), every counted limit (machines, tunnels, browser
terminals, TCP and UDP tunnels, viewers per shared terminal) with the plan's value and any override, a team's seats, and the
grants. `POST .../entitlements` with target `personal:<account>` or `team:<team>` and `{"entitlement","amount"[,"ends_at"]}`
grants `bandwidth` (bytes, running grants add up and add to the period's allowance; an unlimited allowance stays unlimited) or
overrides one limit kind (a value of at least 1, higher or lower than the plan's; a newer override of the same kind replaces
the older one; `seats` only for teams). `ends_at` is optional and must be in the future; the grant stops counting at that
instant by itself. `POST .../entitlements/revoke` with `{"grant_id"}` ends one grant now. Enforcement (machine, temporary tunnel,
tunnel, terminal and seat admission, the bandwidth gate, and the usage the customer sees as "granted") reads plan plus grant
from one place, `internal/planlimits`; an override that lowers a limit below current use deletes nothing, it only refuses new
use. A seats override sets what invitations may fill; it does not grow the team's pool of TCP and UDP tunnels (override `raw_tunnels` too) and directory sync still buys seats from the bought count. SDK limits are the same for every plan and cannot be overridden. Each write needs a reason and an
idempotency key and is audited as `allowance.granted` or `allowance.ended` in the same transaction.
Bans (`POST /v1/admin/accounts/{id}/ban`, `.../unban`, `POST /v1/admin/teams/{id}/ban`, `.../unban`; admin only, typed id in the panel,
`revision` = the version or generation just read, `Operator-Reason` is the ban's recorded reason and what the owner is mailed). An account ban, in one
transaction: the account is suspended and every browser session, CLI login, API/recipe token and machine access session ends (existing
`revokeUserAuthority`); its peer certificates are revoked so its machines lose network access (the status change also advances the relay
revocation generation); every team it owns is suspended with it (members lose access; each gets its own ban row, `cause_ban_id` = the
account's); a `bans` row keeps the reason, the WorkOS subject and the canonical e-mail (case-insensitive, `+suffix` removed), and
sign-in or sign-up with that subject, that e-mail or that account answers 403 `account_banned` and creates nothing. Optional body
`subscriptions`: `keep` (default), `period_end` (Stripe `cancel_at_period_end`) or `immediate` (cancel now): queued in the deletion
outbox (`account_deletion_jobs`, kinds `stripe_cancel_at_period_end` / `stripe_subscription`) for the account's personal and its owned
teams' subscriptions, run after commit with retries. Optional `block_ips` (up to 20 addresses or ranges): blocked with the same
reason. The data stays. The edge answers the takedown page (403 `publication_blocked`) for the hostnames (and custom domains) of the banned account's and
banned teams' tunnels (`blocked[]` in the ingress snapshot, within one 5 s poll; a name beyond the edge's 4096-entry bound is withheld and answers "does not exist").
A ban waits for a sign-in in flight (same canonical e-mail lock) and then revokes the session it created; banning an account that is already banned is a conflict (unban first). Unban lifts the ban rows (the account's
and the team bans it caused), restores sign-in, and does not undo cancelled subscriptions or network blocks; the owner's machines join
again with a new `pb login`. A team ban (`team_ban`) suspends the team, records the reason and takes `subscriptions` the same way.
The admin panel shows "Banned" and the reason on the user and team pages and lists, and filters on it.

IP blocks (`GET/POST /v1/admin/ip-blocks`, `POST /v1/admin/ip-blocks/{id}/remove`; admin only): a block is an address or CIDR (IPv4
not wider than /8, IPv6 not wider than /16) with the operator's reason and an optional end (`ends_at`). While one runs, sign-up,
sign-in (WorkOS callback) and CLI login (device authorize and token poll, API-token sessions) from inside it answer 403 `ip_blocked`;
existing sessions are not cut by address. A range that takes in loopback, link-local, the unspecified address, or an address of the installation's machines or nodes is refused (400); private networks can be blocked. Operator login is deliberately not blocked by address, so an operator can always lift a block; blocked attempts leave no audit row (the recent-addresses list shows only addresses of sign-ins that happened). The address is the trusted client address the server derives behind its proxy
(`PAPERBOAT_TRUSTED_PROXY_CIDRS`; the rightmost `X-Forwarded-For` entry inside the trusted ranges, never a client-supplied header).
`GET /v1/admin/accounts/{id}/ips` (admin only) lists the addresses of the account's recent sign-ins, sign-ups and CLI logins, read from
the audit log (recent rows and packed chunks), so they exist for as long as the audit log keeps events (the plan's audit retention); each is marked when
a running block contains it, and `own` marks the installation itself, which the ban dialog leaves out. Blocks and ranges are audited (`ip.blocked`, `ip.unblocked`).
Relay drain stops new scheduling; resume requires a new heartbeat before ready.

Draining a managed node has two actions. **Drain** (`drain`) stops new connections: the node leaves placement and the
wildcard DNS at once, machines that hold a carrier on it keep it until the drain deadline (10 minutes), then use the
region's other nodes (or the backup region). **Drain and move** (`drain-move`) also wakes every machine attached to
the node so it re-attaches now, and for a relay lists the accounts it serves for handover; the node's carriers end
after 90 seconds (longer than the wildcard record's TTL, so a visitor holding the old address still reaches a carrier
until it expires). Both are audited (`node.draining`, `node.emptied`), take `{"revision": n}`
and the usual `Operator-Target`, `Operator-Reason` and `Idempotency-Key` headers. Node responses carry `carriers`,
the number of machines holding a live carrier on the node: retire a node only when it is 0. They also carry `load_percent` (absent when the node reported nothing in 2 minutes), `in_rotation` (false while the load rule holds a ready node out: an edge out of the wildcard DNS names, a relay out of the relay candidate list; see tunnel-control-plane.md) and `ingress_verified`. `resume` cancels a drain
and its handovers; the node is ready again after its next heartbeat.
Tunnel disable/enable uses the normal configuration-generation and operation
pipeline, so acceptance is distinct from runtime convergence. Team suspension
preserves membership and encrypted data while fencing access; billing provider
subscriptions are not implicitly cancelled by a suspension.

Existing billing recovery endpoints retain their evidence-based restrictions:
retire only proven not-applied expired operations, reconcile checkout against the
actual provider session, and supersede portal operations under the owning billing
rules. Control recovery requeues eligible dead-letter operations. Key lifecycle
and signed release trust operations keep their underlying integrity checks.

Mutation effects, durable retry receipts and their audit event commit
atomically. If an answer is lost after the commit (`operator_result_unavailable`),
inspect the state and retry with the same key. Never issue a different key just to bypass
a conflict or an uncertain provider operation.

## Pricing and runtime billing policy

A server with a Stripe key fills its own catalogue: once a minute it looks for each price it has none for (Pro and Team, a month
and a year; the SAML add-on; the 100 GB top-up) in Stripe by its lookup key (`paperboat-pro-month`), creates what is
missing with the starting price (`server/ee/billing/catalogue.go`), and stores it. What is stored is never changed again: the add-on price in the settings
(`business.saml_addon_cents`) counts only until the server has it. The test
mode and the live mode have separate prices. The key needs Products: Write, Prices: Write and Customer portal: Write; a missing one
is named in the log (`catalogue_ensure_failed`) and the rest of the server runs.

`GET /v1/admin/plans` and `PUT /v1/admin/plans/{plan}` (Settings, Plans) read and change what Free, Pro and Team include and what
Pro and Team cost: traffic, machines, tunnels, TCP and UDP tunnels, browser terminals, viewers of a shared terminal, the relay
speed and the speed once the traffic is used up. The month and the year of a plan share one set. The starting values are in
`server/internal/limits`; after the first start the database holds them, and every server reads a change within half a minute.
More counts at once. Less stops nothing: who has more keeps it and is refused another, and less traffic counts from each customer's
next month. `GET /v1/admin/plans/{plan}/above` counts who has more now. Team's machines, tunnels and browser terminals are safety
ceilings: Team is sold as unlimited. A new price is a new price in Stripe for new customers; subscriptions keep the price they were
sold at, and Stripe's billing page offers the new one within a minute. Secrets, provider accounts, signing trust roots and network
listener configuration remain deployment-owned.

## Activation and evidence

Apply the forward migrations before rolling out this server. Old customer
sessions cannot authenticate as operators. Sentry remains disabled until
its deployment credentials and explicit enable flag are configured. Follow
[support-references.md](support-references.md) for evidence retention/deletion,
release/source-map setup and the live Sentry qualification checklist.

Before production use, qualify the operator login and session lifecycle, Sentry
receipt/grouping/source maps and relevant live provider/runtime convergence.
Database and controlled HTTP-provider integration tests do not establish these
external gates. No frontend, deployment or live SaaS qualification is implied by
the backend implementation.

## Managed regions and runtime nodes

A node for everyone is added like a self-hoster's: in the admin panel open Regions, the region (create it first), **Add node**, and run
the command on the machine. It is **global**: it serves every account. A node added from a customer's console is self-hosted and is none
of this. There is no separate enrolment or credential for managed nodes: the claim writes the node's runtime credential, and the
serving set, wildcard DNS, drains and ingress verification read global installations.

Region actions are `create`, `update`, `enable`, `disable`; node actions are `drain`, `drain-move`, `resume`, `retire`,
`verify-ingress` (with the node's current `revision`) and `site` (`{"site":"Mumbai"}`, no revision). They require the
full admin role. Operations staff may read `/v1/admin/regions` and `/v1/admin/nodes`. Lists use bounded
`limit`/`after`; nodes optionally filter by `region`.

New nodes are unready until actual runtime registration and fresh observations. Disabling a region refuses its nodes'
heartbeats and selection, and drains them. Re-enabling does not silently resume nodes: explicitly resume them. To move
a node to another region, remove it and add it again with a command of the other region. These APIs manage
actual machines; they do not purchase or create cloud VMs.

## Private access domains

Settings > Domains (`/v1/admin/private-domains`) lists the domains every workspace's machine names work under: the server's
own (`PAPERBOAT_LOCAL_ACCESS_BASE_DOMAIN`, which cannot be removed) and up to 7 more. All of them work at the same time.
One is the default, the one shown to workspaces without a domain of their own; until another is picked, and until that one
works, it is the server's own.

A new domain needs the two DNS records its panel shows, also when the server could write to that zone itself: a CNAME at
`_paperboat.<domain>` that proves control, and `*.<domain>` to `127.100.0.1`. The server checks them like a workspace's
domain. Once they are there, computers and app machines pick the domain up by themselves; nothing is installed again. Nobody can
add a domain at or under one of these to a workspace, and one that a workspace has verified cannot be added here.

The Paperboat app that signs in to a server of your own uses the domains under that server's own registrable domain and the one official
servers share by default. It says so when the server uses another one.

## Backups

Production backups are pgBackRest only: see [deploy/pgbackrest/README.md](../../../deploy/pgbackrest/README.md).
The server keeps no backup evidence, endpoint or admin page.

## Oldest allowed version

The admin-only client update policy lives at `GET/PUT /v1/admin/client-update-policy`.
Use the separate operator session and CSRF token, allowed Origin,
`Operator-Target: client-update-policy`, a plain-words `Operator-Reason`,
and an `Idempotency-Key`. Read the current revision before sending
`{"expected_revision":0,"minimum_version":"2026.10.8.1","reason":"Required protocol support","enforce_at":"2026-10-09T00:00:00Z"}`.
The reason is public, nonsecret text of at most 256 UTF-8 bytes; do not include account
information, credentials, or incident payloads. A date is optional: without one,
enforcement begins immediately. Empty `minimum_version`, empty `reason`, and omitted
or null `enforce_at` clear enforcement, including when the release origin is unavailable.
Floors must be real numeric `YYYY.M.D.build` date versions available on every
supported platform currently published from the trusted release directory. A global
floor cannot exceed the oldest published platform asset version: publishing a newer
candidate for just one platform does not make that floor safe for the others.

Policy state, its mutation audit, and the original response receipt commit atomically.
`revision_conflict` requires a fresh read and new intentional request.
`idempotency_conflict` means the same actor/key was reused with different input or reason.
After an uncertain network or `operator_result_unavailable` response, retry the exact
body, key, and reason: identical retries return the original policy response
for seven days. Receipts expire after seven days and are cleaned on the next mutation.
The public nonsecret `GET /v1/client/update-policy` returns the same policy in `data`,
with revision zero and an empty floor before the first mutation.

This floor controls CLI protocol/support availability, not artifact selection or trust.
Signed TUF `minimum_permitted_version` remains authoritative for updater artifact
activation and recovery; setting or clearing this support policy cannot bypass signature,
integrity, freshness, or rollback verification. Only requests marked
`X-Paperboat-Client: paperboat` and `X-Paperboat-Distribution: official` are checked
using `User-Agent: paperboat/<version>`. Local/custom builds and requests without
the official distribution marker are exempt. These headers describe compatibility;
they do not authenticate the caller.
After the enforcement date, feature requests below the floor or with malformed versions
receive HTTP 426 `update_required`, with `minimum_version` and public `reason` details.
Login, token refresh, logout, policy reads, update/release downloads, support diagnostics,
and DELETE/cancel/stop/revoke/disconnect/release cleanup remain usable. Browser sessions,
unmarked machine agents, runtime heartbeats, and already established channels are unaffected.
Policy read outages fail new marked feature requests with an actionable 503 while those
escape paths remain available; authentication and authorization still apply to each route.

Fresh operator setup is covered by migration 055: operator IDs use the production
opaque UUID generator; schema and actor audits resolve authoritative operator rows
instead of the retired ID prefix. Role, CSRF, Origin, session revocation, and unknown
actor rejection remain enforced.
