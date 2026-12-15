# Support references and the error tracker (GlitchTip)

A user supplies **one PB reference**, `support_` followed by a canonical lowercase UUIDv4.
It identifies an operation, including retries, not one HTTP request or one Sentry event.
`Support-Reference` propagates on PB control API requests/responses. Error envelopes use
`error.support_reference`. Existing request IDs, resource IDs, correlation IDs and billing
idempotency keys retain their internal meanings; they are not additional support tokens.
Never inject this header into tunneled application traffic.

## Configuration

Reporting is disabled by default. Server environment variables:

- `PAPERBOAT_SENTRY_ENABLED=true` explicitly enables Sentry.
- `PAPERBOAT_SENTRY_DSN` (or `_FILE`) supplies the project DSN over HTTPS.
- The release is the running build, `paperboat-server:<version>`, set by the binary itself; there is no
  release variable (a static one labelled later builds with an old release).
- `PAPERBOAT_SENTRY_ISSUE_URL` optionally supplies the trusted HTTPS issues page, without
  credentials, query or fragment (for example `https://tracker.example.test/issues/`).

Environment is inherited from `PAPERBOAT_ENV`. No API authentication token is needed to
capture errors. Keep Sentry administration/source-map upload tokens in deployment/build
secret storage; never expose them to endpoint/browser configuration. Disabling reporting
requires no Sentry connection and preserves server evidence and reference lookup.
CLI/daemon and browser reporting are opt-in; see their repository configuration docs.
CLI local evidence uses the running daemon’s existing safe diagnostic ring. If that daemon
is unavailable too, preserve the safe terminal/JSON output: no retained local report is
guaranteed, and PB does not create a second unbounded spool.
The server reports errors and samples traces at `config.DefaultTracesSampleRate` (0.05%; see its comment for the GlitchTip budget behind it); structured logs and metrics are off
(`reporting.logs_enabled`, `reporting.metrics_enabled` and `reporting.traces_sample_rate` in Default()). The overall enable flag remains the
consent/deployment switch; selecting products in Sentry does not turn it on.
There is no automatic raw log forwarding, session replay or user payload capture.
Dashboard instrumentation is outside this milestone.

## APIs and authority

`GET /v1/admin/support/{reference}?owner_id=<user ID>` requires a current authenticated
operator session with `support`, `billing` or `admin` role. Customer browser sessions, team roles and paired CLI credentials
do not grant this authority. An optional owner qualifies the lookup. With only the reference, staff receive matching
records grouped by authenticated owner, including a separate unattributed group.
Client-supplied reference collisions never merge ownership; the response flags truncation. A reference never grants access. The response
contains at most 128 earliest records across owners (32 per owner/reference), safe source identity, release, stage/code, internal
request/event IDs and optional Sentry search links. Sentry search can locate client reports
that never reached PB; client-originated telemetry is untrusted diagnostic evidence.
Do not use it to authorize actions or infer tenant ownership.

`GET /v1/support/{reference}` requires browser or paired CLI authentication and returns only
the authenticated user's report availability/reporting status. It cannot expose stacks,
other owners, Sentry event IDs or links. Both endpoints are `no-store`. Every successful
lookup, including a miss, requires a durable audit write. Audit/storage failure returns 503
without evidence. Revoked staff roles are evaluated by the separate operator session authentication
on each request. WorkOS MFA policy remains a deployment responsibility; this integration
does not claim to establish MFA assurance.

## What is recorded

The server captures 5xx failure codes and panic source stacks at the failure boundary,
plus unexpected HTTP listener and required-worker failures.
Expected 4xx rejections are not error events; operational logs/metrics record their rejected outcome. Panics retain their original goroutine stack;
raw panic values are not logged or reported. The SDK event is reconstructed from approved
reference/component/stage/code/release fields and code frame identity, removing absolute
paths, source context, locals, hostnames, requests, headers, bodies, cookies, URLs, user
profiles, raw error messages and arbitrary breadcrumbs. The cause is reported as `error_message`: the error's text
reduced to the programs' own wording, error codes, Go names, record IDs and IP addresses, with credentials, email addresses, home directory user names,
resource names and other values replaced (`shared/redact.ErrorText`). The response explanation remains
separate from internal source evidence. Sentry grouping includes the stack, so unrelated
`internal_error` locations are not merged solely because they share an HTTP error code.

The core response never waits for Sentry or support storage. Each process admits at most
120 failure records/minute into a queue of 128; a worker uses a two-second storage deadline
and a two-second Sentry HTTP timeout. Its lifecycle is independent of product workers;
shutdown drains with a two-second budget plus at most one in-flight two-second send,
then closes SDK resources before the database. The SDK transport queue is bounded to 32 envelopes. Excess evidence is dropped, not silently called sent.
The first 32 stored failures per owner/reference are retained; later retries do not replace
the initiating failure. No automatic raw-log upload or persistent outbound payload spool
is introduced. SDK capture is labeled `unconfirmed`, never `sent`; disabled and filtered
states are explicit. A missing record can mean offline/local operation, filtering, capacity
loss, storage outage, or expiration; keep the local safe diagnostic export when applicable.


## Operational coverage and signal semantics

| Boundary | Evidence exported |
| --- | --- |
| Server control HTTP | Fixed product family (identity, accounts, teams, billing, admin, machines, terminal/SSH, environment, configuration, files, tunnels/previews, releases, edge/network, support), outcome and duration; safe PB reference and trace linkage |
| WorkOS, Stripe, GitHub and other configured provider clients | Dependency span and outcome/latency, without outgoing diagnostic headers or provider URLs/responses |
| PostgreSQL | Query outcome and duration as child spans where an operation context exists; otherwise bounded independent operations; pool acquired/idle/total, acquire wait/cancellation snapshots; no SQL or arguments |
| Background workers | Named start/termination/failure/cancellation and supervised panic evidence; DNS/certificate, preview lease, connector/configuration and health events from existing typed producers; team retention/entitlement/billing reconciliation results |
| Existing server metrics | All registered bounded metrics and platform counters: identity/connect, terminal operations/retries/snapshots, credentials/revocations, node/route/usage, DNS/certificates, connectors, streams/bytes/queues and request duration |
| Process/exporter | Goroutines, heap bytes, local report drop and cleanup failure counts, plus per-signal configuration/status |
| Native CLI/daemon | Fixed command outcomes, owned control HTTP, approved lifecycle/diagnostic failure/recovery and existing runtime metric snapshots; see native operations runbook |
| Relay/tunnel | Service and owned control dependencies, admission/session/carrier outcomes, capacity/health/backlog and existing cumulative traffic/usage metrics; see their operator runbooks |

Errors, logs, transactions and application metrics are native Sentry SDK signals,
not logs or counters disguised as exceptions. Logs have a fixed message and approved
fields. Sampling traces does not suppress public PB references. Standard `sentry-trace`
parentage is accepted on owned control requests; no baggage is imported and no trace
headers are injected into encrypted peers or tunneled customer traffic. A relay sees
transport operations and counts, not application content inside encrypted packets.

Detailed operation logs/traces/metrics have independent process rate bounds: 600 logs,
300 span starts and 600 detailed metric observations per minute. Cumulative snapshot
exports have a separate 6,000-point minute admission budget. A combined snapshot
rotates through at most 100 series every five seconds, plus startup and shutdown,
with at most 2,048 candidate series. The current complete 779-series vocabulary
fits eight batches (a 40-second cycle); active cardinality determines actual
refresh intervals. `snapshot_deferred` reports observations deferred to later
rotations. Detailed operation limits do not displace these snapshots. The existing registries retain
the authoritative unsampled totals. Counters export as cumulative gauges with `_snapshot`;
histogram sum/count use `_sum_snapshot`/`_count_snapshot`; gauges keep their names.
Detailed `paperboat.operation.count` and duration are bounded observations, not billing
or authoritative traffic totals. Metric dimensions exclude references, traces, account,
resource and machine identifiers. Per-component snapshot queries show the maximum process
value per time bucket, not a sum across replicas. Missing samples are unknown, never zero
health or proof of no failures. Provider receipt, retention and quota exhaustion must be
checked against the deployed Sentry project.

Server support records retain only bounded `operation`, `stage`, producer-owned `code`,
classified `cause`, named Go `error_type`/`error_chain`, bounded `errno`, outcome, severity,
and request correlation. An HTTP response status is stored numerically in `http_status`,
while its cause uses the same finite classifications as other failures. Raw `Error()` text
is not stored or exported; the log record and the Sentry event carry the reduced
`error_message`, which the stored support record does not. The support reference is stable across the request; HTTP status
and PostgreSQL/network causes remain useful when Sentry is disabled. A worker failure is recorded on the first iteration and again only
when its failure class changes or a successful iteration recovers. Cleanup counts include
each failed cleanup pass; its support record and log are emitted on failure and recovery
transitions rather than once per retry.

`GET /v1/admin/reporting` reports process configuration, report drop counts, and cleanup
failure counts under `signals` even when Sentry is disabled; the
[operator runbook](operator-admin.md) documents multi-project errors/logs/traces/metric
APIs and partial-capability responses. Existing billing, account/team, infrastructure
and backup APIs remain the authoritative product/operational state. Diagnostic events
are not audit records or billing evidence. A disabled Sentry integration leaves those
APIs and local diagnostic sources usable.

## Retention, deletion and rollout

Server evidence expires after seven days. Lookups exclude expired rows immediately and a
minute worker deletes up to 1,000 expired rows per pass. This does not delete Sentry events.
Before enabling reporting, the operator must select the Sentry project's retention and
access policy and document it for the deployment. For early deletion, use the Sentry
project's supported event/issue deletion controls; deleting PB evidence alone is not an
upstream deletion request. No terminal/file/ENV content belongs in either system.

Apply the server's normal migration process (baseline migration 1) before running this version.
Configure the precise release on every artifact. Before enabling production reporting,
exercise a synthetic failure, look it up by the displayed PB reference, confirm receipt
in Sentry and readable frames/source maps for that exact release, and check project volume
and retention settings. Local SDK envelope tests do not establish SaaS acceptance.

The design borrows support markers from [Tailscale](https://tailscale.com/docs/account/bug-report),
explicit shareable diagnostics from [NetBird](https://docs.netbird.io/help/troubleshooting-client),
and indexed request investigation from [Cloudflare](https://developers.cloudflare.com/fundamentals/reference/cloudflare-ray-id/).
These are reference-ID patterns, not claims that those products use Sentry internally.
Sentry handles issue grouping and stack inspection; PB owns operation correlation and access.

### Trace sampling and GlitchTip's budget

GlitchTip runs on 512 MB, CPU-capped, beside the server. The budget is about **0.2 transactions a second (17k a day) across
every component**; each component has one sampling value, and the numbers below keep the sum at about 16k a day, under 17k:

| Component | Value | Default | At the expected load |
|---|---|---|---|
| server | `reporting.traces_sample_rate` (`config.DefaultTracesSampleRate`) | 0.0005 | 135 req/s today (PLAN.md PR-03): 0.07 tx/s, 5.8k a day. Ten times the traffic needs a rate ten times lower |
| console, server and browser | `NEXT_PUBLIC_SENTRY_TRACES_SAMPLE_RATE` | 0.01 | about 2 req/s plus as many page loads: 3.5k a day |
| admin panel | `NEXT_PUBLIC_SENTRY_TRACES_SAMPLE_RATE` | 0.1 | a few operators, about 0.1 req/s: under 1k a day |
| relay, edge | `PAPERBOAT_SENTRY_TRACES_SAMPLE_RATE` (`reporting.DefaultTracesSampleRate`) | 0.005 | a process starts at most 128 spans a minute (`maxTraces`), so 128/60 x 0.005 = 0.011 tx/s per process however busy; with six relay and edge processes (an assumption: three regions, one relay and one edge each) that is under 0.07 tx/s, under 6k a day; each further relay or edge process adds 0.011 tx/s, so lower the rate if a region runs many slots |
| pb (every machine) | `PB_SENTRY_TRACES_SAMPLE_RATE` (`errorreport.DefaultTracesSampleRate`) | 0 (off) | see below |

The console and admin also drop everything past 10 error events and 60 transactions a minute per process
(`console/lib/sentry-options.ts` `budget`, `admin/lib/sentry-options.ts`), and their transactions carry the route pattern, ids,
operation names and timings only (`maskTransaction`): no span descriptions, URLs, queries or headers, no outgoing-request
spans, no trace headers to the control plane. Relay and edge send a transaction only for an `Observe` or `ControlTrace` call (an admission, a stream close, a control POST),
never per packet, and the per-process cap of 128 a minute bounds them whatever the traffic; the rate only picks how many of those
reach GlitchTip. They have no per-process budget left over for more: the sum is the server 0.07 + console 0.04 + admin 0.01 + relay
and edge under 0.07 = under 0.2 tx/s.

pb is off by default. A daemon's routine control requests (a settled idle machine makes about 0.58 requests a second, PLAN.md:2568) start
their span sampled whatever the rate (`cli/internal/errorreport/signals.go` `start`) and keep one success in ten plus every failure:
about 0.06 tx/s a machine, so 4 machines already reach the whole budget and 10,000 would send about 600 tx/s. No rate per machine can
keep an unbounded fleet inside a fixed budget, and a pb transaction holds only the operation name, outcome and duration, which its
metrics, logs and failure events (with the support reference) already carry. `PB_SENTRY_TRACES_SAMPLE_RATE` still turns them on for
one machine under investigation; any value above 0 also sends the kept routine requests, so use it on a single machine only.

Structured logs stay off: the servers already write their logs to journald, and the log bridge sends their Error records as
events, so GlitchTip logs would duplicate both and grow with every error loop.

### Hosted fleet attribution and metric meaning

Hosted server, relay, and tunnel processes accept `PAPERBOAT_SENTRY_REGION` and
`PAPERBOAT_SENTRY_INSTANCE` together (server JSON: `reporting.region` and
`reporting.instance`). Region is a public deployment label matching
`[a-z][a-z0-9-]{0,23}`; instance is a stable slot from `slot-01` through `slot-64`.
Assign distinct slots to simultaneously running processes within each
component/region. Reuse slots after replacement; do not generate boot IDs or
copy hostnames, node IDs, customer IDs, or machine identifiers. Both labels may
be omitted; partial or invalid configuration fails. These operator-controlled
labels accompany errors, safe logs, traces, and metrics. Native CLI/daemon
reporting deliberately has no persistent fleet identity.

### Backup and restore operational health

The process-owned health worker reads the latest authoritative backup and restore
evidence at startup and every minute, with a two-second database-query deadline.
It exports `paperboat.backup.state` and `paperboat.restore.state` as fixed integer
gauges: **0 unknown, 1 current, 2 stale, 3 failed, 4 expired, 5 not_configured,
6 unavailable**. `paperboat.backup.age_seconds` and
`paperboat.restore.age_seconds` exist only when evidence was actually read.
Latest evidence is ordered by completion time, so replaying older success cannot
hide newer failure. Configured backup/restore maximum ages and backup retention
control freshness; these are evidence claims, not independent storage-durability
verification. No database identifier, run identifier, credential, or failure text
crosses this metric boundary. Existing authenticated backup evidence routes keep
their authorization and audit requirements.

Set `PAPERBOAT_SENTRY_HEALTH_MONITOR` (`reporting.health_monitor`) to an explicitly
provisioned one-minute cron monitor to detect a missed or hung health worker.
This requires enabled Sentry reporting. Each run checks in successfully only when
both backup and restore evidence are current; unknown, missing configuration,
stale, failed, expired, unavailable, or canceled checks do not claim health.
Without this optional monitor, the state gauges still export when metrics are
enabled. Gauge bucket maxima are historical observations, so consult current
check-in status for alert/recovery state.

### Background reconciliation progress

The mounted server background workers report actual reconciliation iterations,
including successfully checked empty batches. Merely running a goroutine or
receiving a timer tick never advances progress. Registration happens before
workers start, so a worker that never enters its loop remains unknown and then
stale. The registry has 21 fixed worker names and a hard 32-entry bound; optional
unmounted jobs are absent. Retriable loop errors remain failed until an actual
successful iteration, and cancellation never becomes success.

`paperboat.worker.state` has fixed values **0 unknown, 1 current, 2 running,
3 failed, 4 stale, 5 canceled**, with a fixed `worker` enum label.
`paperboat.worker.progress_age_seconds` exists only after a real iteration
finished (successfully or unsuccessfully). A first running iteration is warming,
not known healthy. A running retry retains the previous failed state until it
completes successfully. The authenticated metrics endpoint accepts `worker` for
these two metrics, optionally together with the hosted region/instance pair.
As with other gauges, historical interval maxima are not current state; the
operational-health cron provides the current combined health/recovery signal.

An idle worker becomes stale after five of its actual configured intervals plus
one minute. A continuously running iteration, or a registered worker that never
started, becomes stale after `reporting.worker_stall_timeout` (a config-file duration in
nanoseconds). The default is **30 minutes**, allowed from one minute through 24 hours. This is an
explicit observation threshold, not a new job cancellation deadline. Some DNS
batches perform 100 sequential observations; certificate issuance and
propagation can take longer. Configure this threshold for the deployment's
validated worst complete iteration rather than assuming a request timeout is a
whole-batch timeout.

The existing operational-health cron combines backup/restore freshness with
all mounted workers. It skips check-in creation while initial workers are still
within their startup allowance and no worker is known failed; it never sends a
fake OK during warming. Configure that monitor's startup/missed-check-in margin
to cover this allowance. Once warming completes or exceeds the allowance, runs
report OK only when every worker is healthy and both backup/restore states are
current. Known worker failures are not suppressed by another warming worker.
This uses one monitor, not one paid schedule per worker. At most 46 health metric
observations are produced per minute alongside the independently bounded metric
snapshot collector. The progress wrapper covers lifecycle exits/panics, while
actual loop hooks cover machines, configuration, previews, connector rotation
and drain, DNS, team jobs, edge reconciliation, diagnostic cleanup, and mounted
certificate workers. Per-item durable retry outcomes remain the owning
subsystem's operational metrics; successful batch completion means the batch
finished, not that every external dependency succeeded.
