# Paperboat connector control protocol v1

This document describes the `paperboat.connector` v1 wire contracts that are
still in use: the data-stream admission preface, the data-carrier TLS identity and
the tunnel configuration snapshot payload. The Go implementation is
`shared/connectorprotocol`. (The v1 control session — hello/welcome, renewable
auth, deltas, acks, leases, drain and credential rotation — was removed with the
connector identity stack; the agent carrier replaced it.)

## Migration declaration status

Sections 1–9 and their schemas/vectors describe the connector runtime. Task 24
implements the HTTP/3/HTTP/2 data carrier, per-stream ingress decision, origin
forwarding, and scoped edge limits described below; it does not claim deployment,
browser login, public-listener lifecycle, or regional qualification. The existing preview-tunnel-v1
[Edge migration decisions](../preview-tunnel-v1/contracts.md#edge-migration-decisions)
are the authoritative Task 3b product declarations for audience versus connection
method, exact route/target/owner generations, browser/scoped access, revocation,
lazy activation and inspection. Do not interpret `private_access_http` or
`private_access_tcp` as the replacement browser or native method.

The replacement connector consumes server-issued binding and target authority in
paperboat-edge and independently checks it in paperboatd on every stream before
origin dial. HTTP/3 and HTTP/2 carry the same binding and typed provenance; neither
changes audience or grants access. Current SQL projects public durable HTTP
authority only. Task 26 supplies browser and
scoped machine decisions; login cookies/proofs terminate at the edge and never
enter an application payload. Anonymous public traffic still needs an unexpired
publication binding. Task 27 supplies exact lazy activation ownership. Task 31
captures only in the daemon after authorization, subject to the preview-tunnel-v1
budgets; connector diagnostics never capture payloads.

The server owns resource/policy/route/target generations. Connector session/process,
config/assignment and edge process generations fence transport attachments, not
resource authority. Task 2 owns native pair generations; this connector cannot
mint them. Task 3c must apply the referenced authorization freshness and active-stream
revocation budgets to regional edges without increasing them for failover.

At each owning gate, update protocol declarations, Go producer/consumer types,
resource/dispatch/attachment/private-access and bootstrap schemas, snapshots, and
positive/negative vectors in every affected repository together. Keep current
runtime-backed shapes until that gate, then remove them once: no v2 or permanent
old-frame reader. Private accessor frames disappear after Tasks 19/26 replace their
native/browser consumers; Task 34 checks residual dependencies. This is planned
behavior, not evidence of a passing connected path.

## 1.1. Data-stream admission preface

Each byte stream opened over an authenticated carrier begins with one strict
connector-v1 `StreamOpen` preface. It is a four-byte big-endian JSON length
followed by a JSON object no larger than 16 KiB. The object carries
`protocol`, `version`, `account_id`, `tunnel_id`, `connector_id`, `session_id`,
`process_generation`, `generation`, `route_id`, `request_id`, and `kind`.
`kind` is one of `connector_ready`, `tcp_public`, `http_browser`, `http`, `https`, `h2c`,
`websocket`, `sse`, `grpc`, `tcp_private`, `private_access_http`, or
`private_access_tcp`. The edge rejects malformed, unknown-field, duplicate-key,
oversized, stale-identity, and unauthorized prefices before forwarding any
application bytes. The bearer or reusable session credential belongs only to
carrier authentication and is never repeated in this per-stream preface.

Native private durable HTTP carries the exact signed accessor grant and request
in `IngressDecision.native_authorization`. This is v1 native authority: it is
not a browser viewer grant. The publisher independently rechecks it through
its machine-authenticated ingress admission endpoint on initial admission and
every refresh. The publisher installation and accessor installation are distinct;
account, route, target, carrier/config/assignment, edge epoch, signed request hash,
revocation and expiry must all remain current. Neither a browser cookie nor a
terminal attachment is required. The combined decision remains bounded to 16 KiB.

For replacement ingress, `StreamOpen` is followed by a second strict four-byte
big-endian length and JSON `IngressDecision`, also bounded by the 16 KiB stream
preface limit. It includes `environment_id`, lifecycle (`ephemeral` or `durable`),
exact resource/route/target/host/installation/publication identity and generations,
audience, connection method, protocol/origin/TLS target, connector session/process/
config/assignment generations, edge node/process epoch, policy generation, and any
applicable principal/grant/membership generations. Public decisions contain no
viewer grant. The decision lifetime is at most 10 seconds and active forwarding
refreshes authority every 5 seconds; expiry, mismatch, or revocation closes the
stream without replay. The daemon validates the same current binding independently
before dialing the origin. Application bytes begin only after these prefices.

The authenticated carrier itself is a full-duplex HTTP `CONNECT`, preferring
HTTP/3 and falling back to HTTP/2 from the bootstrap endpoints. The client uses
`/_paperboat/connector-v1` as its request URL; regular CONNECT is routed by its
authority target and HTTP/2 encoding does not require that path on the wire. Its
body carries the bounded libp2p yamux byte session. Each
yamux stream uses its own open/decision prefices followed directly by application
bytes; there are no Paperboat DATA or FIN frames. Native stream/TCP half-close,
backpressure, cancellation, and bounded stream windows carry those semantics.

Edge admission applies shared limits before opening the carrier stream: per
publication, 64 active connections, 10 opens/second with burst 32, and 8 MiB/second
across both directions with burst 256 KiB; per account per edge, 128 active
connections, 50 opens/second with burst 128, and 32 MiB/second across both directions
with burst 1 MiB. Pacing uses chunks no larger than 32 KiB and has no total-byte
cutoff. Successful application bytes, including partial reads/writes, enter the
existing usage meter by environment, route, route generation, ingress, and egress;
carrier and ingress prefices are excluded. Absolute counters span route generations
within the same edge/counter epoch, environment, route, and direction; the highest
observed generation is report metadata. Delayed old-generation bytes and restored
revision partitions remain counted, with signed corrective reports persisted before
startup continues.

The client-initiated private-access kinds are used only by stable hostd after
the local Paperboat CONNECT proxy selects a private hostname. Immediately
after `StreamOpen`, hostd sends one bounded `private_access_stream` frame with
the short-lived server-signed grant and the exact server-normalized request
binding. The binding covers account, machine installation, resource, route,
carrier session, edge node/process epoch, and route/session/process/config/
assignment generations. The edge authorizes that signed grant with the control
plane before opening the target, then replies with one result carrying only
status `200`, `401`, `403`, or `503` and an expiry for `200`. Application bytes
follow only after `200`.

Browser cookies, browser authorization headers, browser-generated proof,
machine bearer credentials, and machine proof never enter the carrier
envelope. Hostd creates machine proof only for the grant-issuance control-plane
request. The edge uses its own edge credential when validating the signed grant.

## 1.2. Data-carrier TLS identity

Every connector data-carrier client certificate contains exactly one URI SAN
for its live connector identity. Paperboat does not use a private X.509
extension OID for this binding. The URI is:

```text
urn:paperboat:connector-v1:carrier:<raw-base64url-sha256>
```

The digest is SHA-256 over the UTF-8 bytes of this exact compact JSON
transcript, with fields in the shown order:

```json
{"account_id":"...","host_id":"...","tunnel_id":"...","connector_id":"...","session_id":"...","process_generation":1,"config_generation":1,"edge_process_epoch":"..."}
```

All identifiers, both non-zero generations, and the opaque edge process epoch
are required. The certificate
is accepted only when the URI SAN equals the expected authenticated admission
identity and the certificate public key equals the enrolled machine identity
key. Missing, duplicate, unrelated, or stale URI SANs fail closed. This exact
session, generation, and edge-process binding prevents overlapping old and
replacement host or edge processes that use the same enrolled machine key or
stable edge node ID from being confused. Route
IDs are excluded because one authenticated carrier multiplexes many
separately authorized `StreamOpen` routes.

## 4. Configuration snapshot

A tunnel configuration has a non-zero `generation`. Its content hash is SHA-256
over the exact canonical bytes (sorted keys, JSON numbers) of the payload.

The payload is exactly a `tunnel_config_snapshot` object:

```json
{
  "schema":"paperboat.preview-tunnel/v1",
  "kind":"tunnel_config_snapshot",
  "tunnel_id":"...",
  "generation":1,
  "name":"...",
  "desired_state":"active|paused|deleted",
  "access_mode":"public|private",
  "stable_endpoint":"https://<generated-name>.<configured-public-domain>",
  "expires_at":null,
  "routes":[{"id":"...","name":"...","protocol":"http|tcp_private", "match_type":"managed_exact|exact|one_label_wildcard|catch_all", "match_hostname":"...", "wildcard_suffix":"...", "path_prefix":null, "origin_scheme":"http|https|h2c|unix|tcp", "origin_address":"...", "preserve_host":true, "host_override":null, "tls_verification":"not_applicable|system|custom_ca|insecure", "tls_server_name":null, "tls_ca":"PEM or omitted", "mtls_credential_reference":null, "connect_timeout_ms":10000, "idle_timeout_ms":90000, "max_concurrent_streams":0, "desired_state":"active|disabled|deleted"}]
}
```

All listed top-level fields and the base route fields are required. Nullable
route settings are sent as explicit nulls. Match hostname and wildcard suffix
are conditional: exact routes carry a hostname, one-label wildcard routes
carry a suffix, and catch-all routes carry neither. Routes are emitted in
deterministic server order. HTTP routes may use HTTP,
HTTPS, h2c, or Unix origins; `tcp_private` routes require a TCP origin. Match
type rules are mutually exclusive: exact forms carry a hostname, one-label
wildcards carry only a suffix, and catch-all carries neither. TLS settings
are only meaningful for HTTPS origins. References remain metadata, never
secret material.

## 9. Verification and ownership

Run `go test ./connectorprotocol/...` in `shared`. Its tests and
`fixtures/ingress.ndjson` cover these contracts.

## Regional registry and selection decisions

Task 3c selects a mirror-style authenticated edge catalog and **Paperboat-owned DNS
publication**. There is no managed load-balancing subscription, new selection service,
or edge-to-edge forwarding mesh. The server is the authority; paperboatd measures
eligible nodes and maintains a primary and hot standby. This section declares the
replacement v1 behavior for Tasks 8/13/24/30, not the current runtime. Existing
control schemas and vectors change with their producers/consumers at those gates.

### Candidate and measurement declarations

| Declaration | Required fields and ownership |
| --- | --- |
| Candidate set | Server-signed `schema`, `account_id`, `endpoint_id`, `authorization_generation`, monotonic `generation`, `issued_at`, `expires_at`, ordered `nodes`; at most 32 entries. Uses existing control signing/verification, no new cryptographic scheme. |
| Node | Opaque `node_id`, `node_generation`, `process_epoch`, role edge/relay, region and independent failure_domain, authenticated endpoint addresses, supported transports, state ready/draining/offline, observed_at, expires_at, capacity_used, capacity_observed_at, optional drain_deadline. Missing/stale health is not ready. |
| Probe observation | Endpoint identity and boot/network generation, node/process identity, transport, monotonic sequence, observed_at, connect_ms, rtt_ms, loss numerator/sample count and typed result. No arbitrary URLs, payloads or credentials. |
| Edge placement | Server-owned resource/route/target and policy generations from preview-tunnel-v1, assignment_generation, primary_node_id, optional standby_node_id, expiry, per-node route/config/certificate/connector readiness acknowledgments. A transport reconnect cannot advance resource authority. |
| DNS publication | Exact managed hostname or verified customer alias target, resource and assignment generations, selected public addresses, provider record IDs and observed state; desired/submitted/verified/failed are separate states. No provider token in this projection. |

Task 8 replaces the registry projection from server `control_tunnel_nodes` and
current selection in `internal/previewattachment/edge_node.go`. Server policy filters
role, region, account scope, transport compatibility, expiry and drain before giving
candidates to a consumer. Geographic proximity is only a shortlist hint. Node
selection never grants resource access, and a registry endpoint is not an arbitrary
origin/probe destination. Diagnostic latency is measured, not supplied by a node
about itself as trusted client reachability.

| Selection budget | Replacement v1 value |
| --- | --- |
| Node heartbeat / stale health | 5 s / 15 s; stale or missing capacity cannot admit new assignments |
| Candidate refresh / expiry | Refresh every 30 s with ±20% jitter; absolute validity 60 s, capped by authority; expiry stops new selection |
| Probe shortlist / concurrency | At most 3 eligible nodes per endpoint, 2 concurrent probes, 2 s deadline each |
| Probe volume | At most 1 KiB application probe payload per direction; at most 6 probe attempts/minute/endpoint, burst 3; reconnect does not reset the limiter |
| Observations | At most 30 s old; carry boot/network generation; changed network invalidates cached reachability |
| Active connector liveness | Authenticated keepalive every 5 s; 3 missed responses or explicit transport failure removes readiness; no payload-generating origin polling |
| Capacity | Reject new assignments at 90% of reported configured capacity; existing authorized streams remain bounded by their original limits |
| Ranking | Lowest measured RTT EWMA (alpha 0.25), then lower loss, lower utilization and stable node ID; relay ranking uses both endpoints as below |
| Elective switch | At least 15% and 10 ms improvement, 3 fresh observations spanning at least 10 s, minimum 60 s dwell; failures/revocations bypass dwell |
| Connection attempt / backoff | 5 s per candidate; exponential 1, 2, 4, 8, 16, 30 s capped, full jitter, one attempt per node at a time |
| Warm connections | At most 2 per authorized placement, shared across resources with compatible placement; standby must be in another failure domain when one is eligible |
| Graceful drain | Stop new assignments immediately; at most 30 s for valid active streams, never beyond resource/authority expiry; then close explicitly |

Refresh and expiry of a candidate never extend application permission. Browser and
edge publication freshness/revocation remain the 10-second/15-second limits in
preview-tunnel-v1. Keep candidate metadata for diagnosis after expiry, but do not
use it as fresh authority. Long-lived authenticated streams may continue only while
their independently refreshed resource authority permits them. Neither a partition
nor lack of an eligible backup widens region policy.

### Common relay coordination

Common native pair authority remains server `internal/peersessions` and the p2p-v1
network/operation declarations; `internal/relayselection` owns ranking. Task 13
replaces the present region-only selector with exact node and failure-domain binding.
The edge connector never mints native pair grants or routes native application data.

The server intersects the two endpoints' current authorized candidate sets and fresh
reachability observations. Rank mutually reachable nodes by summed RTT, then worst-leg
loss, utilization and node ID. Publish one assignment bound to the existing endpoint
pair and authority generation plus a monotonic selection generation, primary and at
most one mutually reachable backup. Each endpoint acknowledges an authenticated
connection to the same node/process and selection generation within 10 s; promote
only after both acknowledgments. Mixed DERP/QUIC and DERP/WSS legs are permitted.
No common candidate is `no_common_relay`, not permission for an inter-region relay mesh.
Stale/duplicate acknowledgments cannot promote a newer assignment; generation change
cancels outstanding preparation. Preserve the healthy old authorized path until the
replacement is ready, subject to expiry/drain; packet routing remains upstream-owned.
Native restoration targets are set before Task 13 implementation using real replacement
evidence from Tasks 6/9 and intended workloads. Missing old Task 2c measurements remain
unavailable historical comparisons, not core implementation prerequisites. Native targets
are never silently replaced with the DNS/browser budget below.

### Publish ready edges through ordinary DNS

The existing server reconciliation owner selects and publishes the exact primary
and ready standby addresses as DNS-only A/AAAA records with TTL **60 s** under the
existing DNS provider. No Cloudflare Load Balancing product is used. Both advertised
edges must hold the same current route/target/config/certificate authority and be
able to serve requests; DNS order does not guarantee primary preference. Use only
publicly reachable addresses, never Tailscale/RFC1918 addresses in public records.
No AAAA record without independently verified IPv6 reachability. A carrier endpoint
for daemon selection remains distinct from a public browser endpoint.

Publish per-resource exact managed records, not one fleet-wide wildcard pointing at
nodes that may lack that resource. Custom wildcard bindings share one owning resource
and placement. A reserved lazy hostname may advertise its eligible activation edges
before forwarding exists: they can authenticate, resolve approved policy and run the
bounded Task 27 activation, but must not claim origin readiness or probe anonymously.
Public explicit previews publish only after readiness. Unknown wildcard requests
never borrow another resource's routing or authority.

The DNS01 adapter `internal/tunnelcert/cloudflare_dns.go` remains TXT-only;
`cloudflare_addresses.go` and `address_reconciliation.go` own separately scoped
A/AAAA operations. The existing server reconciliation lifecycle projects current
assignments and certificate distribution into persisted `edge_dns_publications`.
Deployment-owned `public_ingress_ipv4`, `public_ingress_ipv6` and
`public_ingress_verified_at` on the node are required before first publication;
registration and heartbeats cannot grant public reachability. Zone admission is
shared through PostgreSQL, including concurrent-call limits and Retry-After.
Do not pass A/AAAA writes through an ACME challenge API.
Persist desired generation before provider calls, use one fenced writer per resource,
coalesce superseded work, and verify provider/authoritative results after uncertain
outcomes before retry. Provider writes use a 5 s deadline, at most 2 concurrent calls
and 10 calls/minute per zone, burst 5; bounded backoff follows the table above and
honors Retry-After. Before reading provider state, reserve the three-call budget for
one bounded reconciliation step (list, identity readback, deletion); an unfunded step
returns pending without consuming calls. Perform at most one mutation per step and
refund unused credits. Reuse unchanged verified publication for at most one 60-second
DNS TTL; changed resource/readiness/address identity invalidates that reuse immediately.
Exhaustion reports pending publication, not ready. Record IDs are server-owned;
stale cleanup may not delete a replacement record.

Withdraw unready addresses and fence routes immediately; DNS removal does not revoke
access at an edge. No healthy target means an unavailable resource, never another
account/region or an unready fallback pool. Retain names, DNS ownership and certificates
through connector replacement. At promotion, require matching readiness acknowledgments
for every route sharing the hostname; stage generation changes so mixed DNS cache
contents cannot authorize an old target. TLS remains terminated by paperboat-edge.
Custom domain readiness includes its delegation and resolver TTL behavior; customer
DNS outside the supported bounds does not receive the same recovery claim.

### Recovery targets and infrastructure gate

An edge-process/connector failure with an already usable authorized standby targets
**20 s** to a successful fresh connection made directly to that standby. Full browser
hostname recovery targets **180 s** for the qualification matrix using TTL-respecting
resolvers and fresh request attempts: at most 15 s detection, 30 s publication,
60 s DNS caching, with the remaining budget for connection retry and observation.
These are acceptance targets, not a guarantee for every browser cache or an existing
measurement. DNS may retain stale answers; an already-open HTTP/WebSocket stream
cannot migrate, and partially forwarded requests are never automatically replayed.

Task 30 measures actual hostname requests, including cached-address behavior, rather
than `--resolve` alone. The user-authorized 2026-09-08 gate uses two isolated Docker
edges on Hetzner, live DNS publication, a TTL-respecting recursive cache, Go HTTP/TCP
clients and an actual Chromium session. Exercise cached edge loss, publication changes,
all edges unavailable and restored readiness; reuse control/provider-loss contract checks.
Task 35 owns the broader browser, OS, resolver and geographic-outage qualification matrix.
A resolver/client that exceeds the budget is recorded as unsupported for that bound;
do not claim universal prompt DNS failover or change the target to bless a failure.
[The provider's TTL contract](https://developers.cloudflare.com/dns/manage-dns-records/reference/ttl/)
permits 60-second DNS-only TTLs; it does not prove browser recovery time.

The current Task 30 topology, explicitly narrowed by the user on 2026-09-08, is
Hetzner only: two task-owned Docker edges with independently reachable public test
endpoints. Helsinki's shared server, database and services must remain online and
untouched. This demonstrates simulated edge loss only, not geographic outage survival.
The earlier Mumbai/linux-test ingress proposal is superseded for this gate.

A single ready node is valid `redundancy: reduced`, with no node/region failover claim.
The present server/database also run in Helsinki. Whole-host/region failure cannot
meet the freshness-bound availability target unless control authority and its
persistence survive that failure domain. linux-test alone does not establish this; Task 30
requires a surviving control-plane deployment or an explicitly narrower availability
claim. No offline authorization grace is introduced to mask it.

Task 3 records these facts and requirements; Task 30 implements and qualifies DNS
publication and regional deployment. Task 26 still requires the browser hostname/PSL
isolation gate in preview-tunnel-v1. No infrastructure purchase, DNS mutation, managed
load-balancer activation, or replacement ingress deployment is implied by this document.

### Edge removal inventory

Paths are repository-relative. Keep the current runtime until the named replacement
passes; remove its obsolete producers, consumers, fixtures and configuration together.
Task 34 checks residual wiring, not a permanent dual-stack period. Applied migration
history remains history; remove obsolete live columns through a new forward migration.
Shared carrier/route/bootstrap machinery is adapted where still required, not deleted
when supported native consumers still use it. linux-test's unrelated deployment-host Caddy is outside this inventory.

| Existing surface | Owning replacement/deletion gate |
| --- | --- |
| Server `internal/controlplane/node_reconciliation.go`, `tunnel_edge_reconciliation.go`, `tunnel_edge_routes.go`, `internal/previewattachment/edge_node.go`, `internal/db/queries/control_plane.sql` and generated counterpart; origins in migrations 133/134 | Task 8 owns expiring registry/candidates; Task 30 owns ready primary/standby route assignments and public publication. Remove one-row selection, nullable-heartbeat eligibility and use of edge_pool as a physical failure domain |
| Server `internal/relayselection/selector.go` and tests, native peer projections | Task 13 replaces region-only two-ended ranking with exact authorized common-node coordination; native private access cleanup is Task 19, not release Task 23 |
| Tunnel `internal/edgehttp/policy.go`, `private_access_stream.go`, `private_connection.go`, old access grant control and private Caddy bridge tests/config | Task 26 replaces browser machine/PAC authority; Task 19 owns native private TCP; remove accessor frames only after both consumers move |
| Server `internal/tunnelv1/domain_reconciliation.go` and tests/SQL/OpenAPI; `internal/tunnelcert/acme.go`, `cloudflare_dns.go` and tests | Task 29 owns domain/certificate lifecycle and DNS01 authority; Task 30 adds separately scoped address publication and withdrawal. Keep provider secrets out of projections |
| Tunnel `internal/caddyconfig`, `internal/certbroker`, `internal/runtime/certificate_broker.go`, certificate/runtime tests | Task 29 replaces Paperboat's Caddy TLS/config automation with the edge-owned certificate path; preserve issuance, renewal, revocation, custom domain and distribution proofs |
| Tunnel `internal/node/state.go`, `manager.go`, `health.go`, `internal/route`, `internal/edgehttp/durable_carrier_transport.go`, related control/main wiring and tests | Task 30 adapts readiness and primary/standby observations; within-one-edge origin-carrier replica selection does not count as regional ingress recovery |

Current `connectorprotocol/bootstrap.go` and `connector_bootstrap_v1.sql` preserve
useful short-lived descriptor, endpoint pinning and generation constraints; they are
not evidence of the new public catalog. Task 8/24 update their relevant projections
and tests with the registry producer, without an unreleased v2 or a second source
of placement truth. Required Task 30 regressions include wrong-pool/region selection,
stale/missing heartbeat, process restart, late-ready ACK, stale detach, shared-origin
failure, DNS write ambiguity and recovery to preferred placement after an outage.

### Native relay lifecycle v1 (Task 13)

`POST /v1/relay/nodes/start` and `POST /v1/relay/nodes/observe` use the existing
`bearerEdgeControl` authenticated control-plane handler. They grant no new account,
region, endpoint or peer-relay service authority: startup accepts only an existing
operator-provisioned relay registry row. Start compares `expected_generation`, installs
a fresh `process_epoch`, increments node generation and initially publishes not-ready.
The same pending start is idempotent after a lost response. A competing generation or
stale process heartbeat fails with `409 relay_node_fenced`; unknown nodes cannot register.

Observations bind exact node ID, node generation and process epoch, report readiness,
drain and measured active connection count, and carry at most 256 distinct admitted
`account_id`, `endpoint_id`, `generation` subjects. Counts cannot exceed the preprovisioned
capacity (at most 256). Server receipt time controls freshness; client timestamps cannot
extend authority. Drain is irreversible within a process epoch. A new startup is required
after process fencing or registry expiration.

An observation renews the regional registry for at most 60 seconds, retaining the existing
15-second health/capacity freshness checks. The response `expires_at` is a separate
15-second control lease. The command observes every three seconds, preserves existing
connections through transient control loss only within that lease, and closes them on
expiration. This leaves room for 15-second relay credential renewal without issuing
artificially short grants. Stopped processes publish drain and release listeners/workers.

Responses include only relevant newer endpoint revocation generations. Native authority
mutation triggers update `relay_revocation_generation`; ordinary configuration refresh
increments its delivery generation without revoking compatible live grants. The relay
applies newer floors using `Server.Revoke`, closes affected connections and rejects old
admission. Unknown or newly policy-excluded subjects are fenced above their observed
generation. Observations contain routing identifiers and numeric authority/capacity
metadata only, never tokens, private keys, application content or user file payloads.

When the registry advertises `peer_relay`, the lease includes its exact public
`peer_relay` service descriptor. Command startup and health observation require the
configured service to match that descriptor; missing, unexpected or mismatched UDP
service identities cannot publish readiness. DERP-only nodes omit that field.
