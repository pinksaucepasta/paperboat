# HTTP API Contract

Status: implemented contract baseline.

This document freezes the `paperboat-server` HTTP/JSON contract shape for production
implementation. Endpoint behavior remains server-side authoritative; clients are
untrusted.

## General Rules

- JSON field names use `snake_case`.
- IDs are opaque strings. Ordinary IDs use a full singular noun
  followed by `_` and canonical lowercase UUIDv4, with no legacy format alternatives.
  Entity type and authorization come from fields and authoritative resource state,
  never a parsed prefix. See [identifier decisions](decisions.md#identifiers-and-naming)
  for cryptographic formats and the coordinated rollout boundary.
- State enums are lowercase strings.
- Mutations that create provider resources require idempotency keys.
- Billing-impacting and irreversible mutations write audit events.
- Provider credentials, tokens, SSH keys, API keys, and secrets are never returned.
- `paperboat-server` does not proxy live terminal, tunnel, or WebSocket traffic.

## Response Shape

Success responses:

```json
{
  "data": {}
}
```

Error responses:

```json
{
  "error": {
    "code": "machine_not_ready",
    "message": "Machine is not ready for connection.",
    "support_reference": "support_550e8400-e29b-41d4-a716-446655440000",
    "request_id": "req_...",
    "correlation_id": "...",
    "details": {}
  }
}
```

## Cross-Cutting Headers

Requests:

- `Authorization: Bearer <token>` for non-browser clients where approved.
- Cookie session plus CSRF header for dashboard browser writes.
- `Idempotency-Key` where the operation contract requires it, including machine enrollment (`POST /v1/machine-enrollments`),
  checkout/customer portal, configuration repository provisioning and resource mutations.
- Resource ETags or explicit expected versions/generations for optimistic concurrency,
  as defined by each operation in [OpenAPI](../openapi.json).

Responses:

- `Request-Id` on every response.
- `Retry-After` (seconds) on `429 rate_limited` responses.

## Endpoint List

### Health

- `GET /.well-known/jwks.json`
- `GET /v1/client-configuration`
- `GET /v1/schemas/{name}`: the JSON Schema of the `policy`, `recipe` or `config-sync` file, public, without the envelope
- `GET /healthz`
- `GET /readyz`

### Auth and Session

- `GET /v1/me`
- `GET /v1/auth/workos/state`
- `POST /v1/auth/workos/callback`
- `POST /v1/auth/logout`
- `GET /v1/auth/csrf`
- `POST /v1/auth/device/authorize`
- `POST /v1/auth/device/token`
- `POST /v1/auth/device/cancel`
- `GET /v1/auth/device/requests/{user_code}`
- `POST /v1/auth/device/requests/{user_code}/approve`
- `POST /v1/auth/device/requests/{user_code}/deny`
- `POST /v1/auth/token/refresh`
- `POST /v1/auth/token/revoke`
- `GET /v1/auth/cli-client-sessions`
- `DELETE /v1/auth/cli-client-sessions/{cli_client_session_id}`

The machine/session contract, polling outcomes, rotation, and revocation behavior are frozen
in [cli-authorization.md](cli-authorization.md). Browser approval uses cookie plus CSRF;
CLI machine reads and connects use scoped Paperboat bearer access tokens. Revoking a CLI login session fences ENV delivery without requiring personal or Team ENV key rotation.

### Selected workspace

`GET /v1/workspaces` returns `{items:[{id,name,kind,role,approve_new_machines?}]}` in the
normal data envelope: Personal first (`id: "personal"`), then active, nonsuspended team memberships.
`personal` is reserved and cannot be a team ID. Selection uses one identity; it never
changes credentials, enrolls a machine again, or transfers existing resources.

User machine/resource reads and management requests carry `?workspace=personal` or an
exact team slug. Unknown or revoked selections fail; they do not fall back to Personal
or borrow a grant from another team. Signed tunnel creation also includes the
same `workspace` in its signed JSON body. Query-only selection and mismatched body/query
are rejected. Internal machine lifecycle requests without a user selection remain bound
to their exact authorized resource.

Tunnels and terminal sessions persist nullable `owner_team_id`: null means
Personal, and a team ID fixes ownership independently of publication audience and host
ownership. Ordinary updates cannot transfer ownership. Switching changes new work and
selected inventory; running resources keep their ownership and lifecycle. Team membership
alone never grants remote execution. Exact selected-team machine capabilities are required;
a personally owned signed host can publish its own service to its selected team using its
existing host capability, without granting that team general access to the machine.
Team publication also requires the team's active subscription. Tunnel
creation reject an unpaid team with `403 team_subscription_required`, outcome
`unchanged`, and recovery action `manage_team_billing` before allocating a resource
or operation. The signed proof uses the canonical URL path; the signed JSON body
binds workspace selection and must agree with the query selector.

A team terminal descriptor requests the selected team's terminal capability alone.
Personal ownership of its host does not add file-transfer or private-access authority
inside team scope. `file_transfer` is optional in a terminal descriptor; clients validate
it when present, and shared viewer/controller descriptors cannot include it. Personal
descriptors retain their existing explicitly eligible bundled capabilities.

ENV scope inventories and explicit key-management targets follow the selected workspace;
a conflicting explicit target returns `409 workspace_target_conflict`. Host ENV
layers are kept per workspace, so publishing a layer for one workspace never replaces
another workspace's layer for the same machine. Configuration
status and adoption management follow the assignment's existing `adopted_team_id`; team
default operations require that exact selected team. Repository credentials and GitHub
inventory remain owned by the authenticated identity. Selecting a team does not share
those credentials, adopt a default, or apply configuration to a host.

### Personal and team subscriptions

- `GET /v1/billing/workspaces/personal`
- `GET /v1/billing/workspaces/personal/products`
- `POST /v1/billing/workspaces/personal/checkout`
- `POST /v1/billing/workspaces/personal/portal`
- `POST /v1/billing/workspaces/personal/topups`
- `GET /v1/billing/workspaces/teams/{team_id}`
- `GET /v1/billing/workspaces/teams/{team_id}/products`
- `POST /v1/billing/workspaces/teams/{team_id}/checkout`
- `POST /v1/billing/workspaces/teams/{team_id}/portal`
- `POST /v1/billing/workspaces/teams/{team_id}/topups`
- `GET /v1/billing/workspaces/teams/{team_id}/seats/preview?quantity=N`
- `POST /v1/billing/workspaces/teams/{team_id}/seats` (`{quantity, shown}`: `shown` is the preview the buyer saw; priced at its `priced_at` for up to an hour; 409 `seats_changed` when it no longer holds)

Product discovery uses `limit` (1–200, default 50) and `offset`, returning
`{items,pagination:{limit,offset,total,next_offset}}`. Each product includes its
catalog type, version and verified `unit_amount` in currency minor units,
`currency` and recurring `interval`. Unverified price fields are null and cannot
be selected for Checkout. Workspace overview also includes the current product.
The client displays price and affected Personal or Team scope before calling
Checkout; Team prices are per purchased seat, with seats_bought and seats_used shown separately.
Checkout requires `product_version` alongside the selected product code and
rejects a changed catalog entry with `409 product_changed` before a provider
operation, so the client reloads prices for review. Taxes and the final total
are confirmed by the provider. Return URLs do not establish payment success;
only the verified workspace subscription projection does. Top-ups take the same body plus
`quantity` (a whole number up to the configured maximum) and need a paid workspace plan
(`409 paid_plan_required`).

See [provider contracts](provider-contracts.md) for ownership, quantities and recovery.

### Teams

Removing a machine revokes that machine and stops all future ENV delivery to it, including already-connected sessions. It does not require ENV key rotation or change the personal or Team key epoch. The removed machine may keep the old key and any ENV it already downloaded. Rotating ENV keys is an optional Owner/Admin action for lost or compromised devices. Member removal and ENV grant revocation behave the same way: they never withhold ENV from anyone else and never block team writes.

- `GET /v1/teams/{team_id}` returns the current team state, including `env_status` as
  `not_initialized`, `ready`, `suspended`, or `deleted`. A role never grants ENV
  decryption by itself. Removing a machine or a member never changes it: rotation is the owner's explicit action.
- `GET /v1/teams/{team_id}/activity?cursor={opaque}&limit={integer}` returns
  `{items,next_cursor}`. Each item contains `id`, `actor_account`, `action`, `created_at`,
  and allowlisted `metadata`; `action` omits the stored `team.` prefix. `limit` defaults
  to 50 and is capped at 200. The cursor is opaque and scoped to the selected team.
- Every activity page rechecks current membership and permits only the active owner or an
  active admin. Removed members, ordinary members, and deleted teams cannot read activity.
  Activity remains visible for 90 days and expired rows are physically removed in bounded
  batches. Payload contents, ENV secrets, terminal contents, keystrokes, and file contents
  are excluded from activity metadata.

The CLI surfaces these contracts through `pb team get` (`env_status`) and
`pb team activity TEAM [--limit N] [--cursor CURSOR] [--json]`. The dashboard exposes
activity only to current owners/admins and shows actionable ENV rotation-pending state.
Lifecycle details are in the CLI [`team-lifecycle.md`](../../../cli/docs/team-lifecycle.md)
guide.

### Configuration Sync

User-edited configuration sources are HuJSON (`.jsonc`): shared `.paperboat/config-sync.jsonc`
and the machine file reported by `pb config sync path`. Empty or comment-only machine
files inherit shared defaults. These source files are not HTTP payloads; config
assignment, approval, and runtime API bodies remain JSON.

- `POST /v1/config-repositories` connects `provider=git` using `external_ref` as an
  explicit Git endpoint, `display_name` and optional `branch` (default `main`). The
  server stores an opaque authoritative repository identity and makes no outbound
  probes. Custom credentials remain on machines; GitHub connection behavior is unchanged.
  Repository access grants expose `transport`; custom grants have no provider password.

- `GET /v1/config-sync/status` requires an authenticated account (Personal workspace unless
  another is selected) and returns the authoritative policy plus bounded environment, assignment, consent, helper,
  repository, revision, conflict, and recovery state. Stale helper observations are `offline`;
  unassigned environments are `disabled`.
- `PUT /v1/machines/{machine_id}/config-assignment` accepts independent
  `pull_repository_id` and `push_repository_id` targets plus explicit `automatic_updates`,
  `path_rules` and `repository_bindings` as defined in [config-sync.md](config-sync.md).
  Both arrays are returned on assignments and runtime descriptors; absent/empty rules
  mean no managed files. The runtime also returns `assignment_version`.
  Changing only update policy preserves the active personal assignment identity and sync baseline;
  version fencing, renewed consent, approval clearing, and credential revocation still apply.
  Changing targets, path rules, repository bindings, mode, warning revision, adoption, or re-enabling a revoked assignment creates
  a new identity. Personal targets belong to the authenticated account. `POST .../approve` binds approval
  to the exact currently observed pull revision and assignment version; stale revisions fail.
- `GET /v1/teams/{team_id}/config-repositories` lists the repositories a team connected, `DELETE .../{repository_id}`
  removes one. `POST .../git` (`external_ref`, `display_name`, `branch`) connects one by its address, also from pb: the
  server gets no credentials and makes no request to it, its ID comes from the address, and each machine reads it with
  its own credentials like a personal `provider=git` one. Names are unique in the team, as in an account: `409
  repository_name_taken`. A `config_sync` rule is written with the name and stored with the ID.
- `PUT /v1/teams/{team_id}/config-repositories/{repository_id}` connects a GitHub repository: owners and admins, console
  session only. It checks with GitHub that the person administers the
  repository in an installation of the App, and connects it or repairs a connection that ended (`state: "ended"`).
  Which machines use one is only the policy's `config_sync`. The server then reads it with an installation token for
  that one repository, contents read only, made per request; no member needs a GitHub connection, and the connection
  stays when the person who made it leaves. Machines only pull: another mode answers `409 repository_read_only`.
  With `"allow_other_repository": false` in the rule, another repository answers `409 repository_not_allowed`.
- A `config_sync` rule with `"start": "automatic"` is started by the server (`controlplane/config_team_sync.go`, every
  15 s): it sends an online machine the same signed single-use `POST /v1/config-plans` as the console's start, with
  `team_policy`, and saves the answer with source `team_policy`. A machine the team owns needs no answer and no member. A
  member's own machine needs its owner's: `GET /v1/config-sync/team-requests` lists what waits, and
  `PUT /v1/machines/{machine_id}/config-assignment/team-request` (`repository_id`, `accept`) answers; agents and API tokens
  get `403`. Consent on an assignment with that source, and removing it, are the same answers. What no longer holds (the
  rule, the plan, the machine's place in the team, the answer) is refused at the next repository access and then ended.
  A machine syncs from one place: another team's rule only asks while something syncs, `replaces` in its request (and
  `syncs_from` beside the consent warning) names that, and accepting one team ends the acceptance of another. Assigning
  another repository by hand takes an acceptance back.
- `POST /v1/config-sync/environments/{environment_id}/conflict-resolutions` accepts
  native user bearer authentication with `machines:connect`; browser sessions still
  require a trusted Origin and CSRF. The adjacent `/force` route uses the same
  authentication boundary and takes `scope` (`path` or `config`) and a `force_pull` or
  `force_push` action with its exact confirmation text. Resolution records an explicit
  `keep_local` or `keep_remote` action (`keep_local` is refused with `409 mode_forbids_publication`
  on a pull-only assignment) against the current assignment version, remote revision, relative
  path, and deterministic conflict revision. Stale actions return `409`
  (`conflict_resolution_stale`, or `force_request_stale` on `/force`).
- `POST /v1/config/conflict-resolutions/pending` and
  `/v1/config/conflict-resolutions/acknowledge` require helper proof and the current
  assignment-bound config credential. A helper sees only its active binding and acknowledges
  only after the selected result lands.
- `POST /v1/runtime-observations` accepts authenticated runtime presence: `environment_id`,
  `resource_id` and `sampled_at` are required, and the native runtime also sends its
  `reporter_version`. It may carry the optional objects `runtime_diagnostics`, `availability`,
  `machine_services`, `lazy_runtime` and `update`. The body is strict
  (unknown fields return 400) and at most 1 MiB. It requires the current signed machine
  proof. Success returns HTTP 202 with `{data:{accepted:true,update_observation_recorded,...}}`
  plus the machine's current `machine_capabilities` (which services its home policy leaves on
  for everyone: a `src ["*"]` deny turns one off), `machine_services_policy` and
  `file_transfer_policy` when they apply.
- The same endpoint accepts a join-only `terminal_join` observation containing
  `access_session_id`, `terminal_session_id`, and `attachment_id` alongside the required
  `environment_id`, `resource_id`, and `sampled_at` fields. It requires the current signed
  machine proof and exact current team, membership, binding, grant, access, and terminal-role
  generations. Success returns HTTP 202 with `{data:{recorded:true}}`.
  Malformed or mixed observations return 400, invalid current terminal access returns 403,
  and unavailable durable audit recording returns 503. This metadata-only event is distinct
  from `terminal_session_access_authorized` and never records terminal contents.

### Signed Updates and Maintenance

- The native installation and signed-release matrix is exactly macOS (`darwin`) ARM64 and
  Linux AMD64 and ARM64. Darwin AMD64 and Windows descriptors and release indexes are rejected.
- First installation and update decisions use a TUF-verified
  `paperboat.release-index/v1` target. The signed index carries the artifact digest and length,
  platform and architecture, worker/supervisor compatibility bounds, minimum version, revocation,
  and a deterministic rollout policy.
- Cohort eligibility is stable for `(cohort_seed, machine_id)`, is evaluated locally from the
  signed policy, and fails closed for revoked releases, unsupported targets, invalid windows, and
  machines outside the signed percentage. The control plane does not accept a mutable cohort
  override from a client.
- `POST /v1/runtime-observations` accepts an optional `update` object with schema
  `paperboat.update-observation/v1`. The server authenticates it with the machine proof and
  fences late or replayed state using installation generation, worker generation, operation ID,
  boot ID, timestamp, and a payload hash. Stale observations never replace newer status.
  Authenticated runtime presence is recorded independently from optional availability and update
  observations. A stale, invalid, or conflicting auxiliary observation is omitted from durable
  status and reported by stable code in the accepted response's `auxiliary_rejections` list; it
  never makes a live runtime appear offline.
- `GET /v1/machines/{machine_id}/update-status` returns the latest durable update observation.
- `GET /v1/machines/{machine_id}/network-latency` lists the fresh (under one hour) connect times the machine measured to the edges and relays it can use; `PUT` (machine manager, `machines:connect`) lets its signed-in daemon report relay times; one signed in with a scoped API token reports for the machine it signed in on and no other. A report with an empty list says that no relay answers the machine; `GET` then carries `relays_silent_since` and no relay times until a report has one. Edge times travel on the runtime attachment (`edge_latency`) and count only for candidates the server issued. Display data only.
- `GET /v1/machines/update-summary` returns a fleet page for the selected `workspace` (Personal by default) and complete filtered state counts. It accepts `limit` (1–200, default 50), `offset`, literal case-insensitive `q`, and update `state` (including `not_reporting`); `pagination` supplies `total` and nullable `next_offset`. Team selection uses current membership and the same machine management/capability visibility as machine inventory; Personal excludes team-owned and foreign machines. Machines that have
  not reported update state are explicitly counted as `not_reporting`; they are never folded into
  healthy or idle results.
- `GET|POST /v1/machines/{machine_id}/maintenance-approvals` lists or requests an explicit,
  owner-scoped approval. Requests require `Idempotency-Key`, bind to one target version and
  action, and expire within 24 hours. `POST .../{approval_id}/approve` and `/reject` are
  optimistic, audited state transitions. Approval never bypasses TUF verification or local
  compatibility checks.
  GET accepts `limit` (1–200, default 50), `offset`, literal `q`, and `state` (pending/approved/rejected/expired/consumed). The response includes `items` and `pagination` with complete filtered `total` and nullable `next_offset`, ordered by creation time and ID descending. Due pending approvals expire before counts and page reads; exact machine management authority is checked before this transition.

### GitHub

- `GET /v1/github/status`
- `POST /v1/github/oauth/start`
- `POST /v1/github/oauth/callback`
- `DELETE /v1/github/accounts/{account_id}`

A person connects several GitHub accounts, each known by GitHub's number for it (a login can be renamed). Connecting the
same account again renews it. A config repository keeps the account it was connected through and is always used with that
account's token. One account that GitHub refuses never affects the others. The private config repository is made only on
the account connected first.

Expiring GitHub user access tokens renew using the stored encrypted refresh token.
Renewal serializes with reconnect and revocation, rotates both credentials, and
never retries the provider operation inside a database transaction. Temporary
provider failures preserve credentials for retry; an invalid or expired refresh
credential reports disconnected and requires reconnecting GitHub.

### Machines and native access

- `GET /v1/machines`
- `POST /v1/machines/setup`
- `POST /v1/machines/{machine_id}/connection-descriptor`
- `GET /v1/machines/{machine_id}/connection-readiness`
- `GET|POST /v1/machines/{machine_id}/terminal-sessions`
- `POST /v1/sends/prepare`

Machine terminal descriptors support authenticated CLI access to the same enrolled
source and target machine. Create-and-connect accepts
`create_session: {name, idempotency_key, client_starts?}`; with `client_starts` the client starts
the shell itself in a folder it tells only the machine. Otherwise the machine uses its workspace
root. Launch failure never falls back.

Every enrolled machine can initiate authorized access and serve its enabled capabilities.

`POST /v1/sends/prepare` is the one-call `pb send` setup. It takes
`destination_machine_id` (an exact machine ID; alias resolution is the
client's), validates `transfer_mode` (`automatic` or `unlimited`), reads the sender's account preferences when
`transfer_mode` is empty, creates the Team Inbox request with the existing
`(sender, operation_id)` idempotency target, and mints the file-transfer
descriptor inline when the request is `approved` or `not_required` (own
machine, which skips request binding like the descriptor route). `pending`
returns `202` with a null descriptor; the client polls
`GET /v1/team-inbox/requests/{request_id}` and then calls the existing
`POST /v1/machines/{machine_id}/file-transfer-descriptor` once approved.
`stored` returns `202` with `stored:true` and a null descriptor. An offline
destination without a team bucket returns `409 machine_offline`, with
`details.no_team_storage: true` for a teammate's machine, keeping the send's
existing offline grace; every other error code is the inbox or
descriptor route's own code (`transfer_too_large`, `team_inbox_*`,
`invalid_transfer_intent`, `outside_token_scope`, `outside_recipe_reach`).
Authentication, scopes and workspace selection are the descriptor route's:
device bearer, `machines:connect`, no new scope. Recipe sessions are refused, as
for the inbox route. A scoped API token sends only from the machine it signed in
on to its creator's own machines its scope gives `files` on, so it never creates
an inbox request; anything else is `outside_token_scope`. The workspace selector is
validated but does not scope the inbox request.
Incoming terminal/exec, managed SSH, file receiving, tunnel serving, keep-awake and
ENV injection default on; a deny rule in the machine's home access policy turns a service off
(for its owner too). Turning an incoming service off does not disable outgoing access, and it
never replaces exact-resource authorization, revocation or readiness.

### One list of tunnels

- `GET /v1/tunnels` (`workspace`, `q`, `state=live|paused|ended`, `owner`, `machine_id`, `cursor`, `limit`) returns the
  workspace's tunnels, lasting and temporary together; a temporary one carries `lease`. `lifetime=lasting|temporary`
  narrows to one kind. What runs comes first, newest first, then paused tunnels; ended temporary tunnels and tunnels past
  their time limit are listed only with `state=ended`. `counts` says how many are live, paused and ended under the other
  filters.

### A new tunnel's address

- `POST /v1/tunnels` and `POST /v1/machines/{machine_id}/tunnels` take an optional `subdomain`: the label the address starts
  with. It is refused with `subdomain_taken`, `subdomain_reserved` or `invalid_subdomain`, and with `address_not_available`
  where the workspace serves tunnels on its own edges and for a TCP or UDP tunnel, whose address is `<region>.<base>:<port>` (on own edges `<region>.<domain>:<port>` while DNS has the region's record, else `<ip>:<port>`).
- Both take an optional `udp_origin` beside a public `tcp` origin: one tunnel with a TCP and a UDP route at one address and one
  public port number. Both routes are created, or neither.
- `GET /v1/tunnels/subdomain-availability` (`subdomain`, `protocol=http|tcp|udp`, `workspace`) says whether a new tunnel can
  have the label (limited like address changes) and names the `domain` the address is under. An empty `subdomain` asks only for
  that domain. Clients show this domain and never build an address themselves.

### Temporary tunnels

- `POST /v1/tunnels` with a `lease` (`owner_machine_id`, `owner_session_id`, `owner_session_kind`) creates one temporary
  tunnel plus a resumable create operation. A dashboard request may select any currently online owner machine in the
  account. A request made by the owner host must carry its renewable machine identity
  and exact request proof; the server derives the machine actor from that proof and
  does not use a CLI client-session ID as a machine identity. Every 202 operation and
  exact 200 replay also returns `X-Paperboat-Operation-ID` with the durable server
  create operation ID. Hosts use this safe header to resume local carrier work; the
  operation ID is never added to the tunnel resource. The response is an operation
  while dispatch or readiness is pending; it never publishes a usable tunnel before
  readiness.
  The request requires `owner_session_kind`: `local_lease` for a live hostd-issued
  owner lease or `foreground` for the selected runtime lifetime. The server stores
  the kind unchanged and signs it with dispatch; callers cannot select the internal
  `lazy_runtime` kind. Session IDs do not select lifecycle behavior.
  The request always includes `domains`, which may be an empty array and may
  contain at most eight normalized exact, apex, or one-label wildcard hostnames.
  An account selecting a self-hosted-only tunnel pool must supply a custom domain;
  an empty domain list returns `400 tunnel_domain_required`, changes no state,
  and directs the caller to `configure_tunnel_domain_or_pool`.
  Domain rows are created in the same transaction as the lease. The managed
  Paperboat endpoint remains immediately usable while DNS and TLS for
  custom aliases reconcile independently.
- `POST /v1/tunnels/{tunnel_id}/make-permanent` (`{"name"?}`, `Idempotency-Key`, `If-Match`) drops a live temporary
  tunnel's lease. It is the same tunnel: ID, address, access mode, allowed people, IP rules, custom domains and team shares
  stay; only the time limit goes. One transaction checks everything creating a tunnel checks and changes nothing on a
  refusal: the plan limit error, `tunnel_name_conflict`, `tunnel_ended`, `tunnel_owner_required`, `tunnel_not_permanent`
  (a shared file, or a TCP temporary tunnel with a list of people).
- A temporary tunnel gets its custom domains with its creation and its response includes them in a bounded `domains`
  array. Lease renewal advances the alias target generation atomically; stop, expiry or owner loss withdraws aliases
  immediately while retaining user-owned DNS and enforcing the reuse quarantine. Edge admission publishes only
  DNS-verified, certificate-ready aliases for the exact generation.
- `POST /v1/tunnels/{tunnel_id}/readiness` is machine-authenticated only. It requires
  `Authorization: Bearer <machine-identity>`, the same value in
  `X-Paperboat-Machine-Identity` when that header is sent, a strict unpadded
  base64url `X-Paperboat-Machine-Proof`, `Idempotency-Key` equal to the server create
  operation ID, and the exact current strong `If-Match` lease ETag. The proof binds
  method, path, body, machine, installation generation, and operation ID. The strict
  body is `{owner_machine_id, owner_session_id, allocation_state, edge_state,
  origin_state}`; all three readiness dimensions must be `ready`.
- A successful readiness call returns the updated tunnel and its new strong
  ETag. If a host retries after an uncertain response, reusing the same operation key,
  proof, body, and original ETag returns the already-ready lease/ETag. A different
  owner, session, operation key, proof, body, or generation remains unauthorized or a
  precondition conflict. Browser authentication cannot complete this CAS.

### Tunnel Origin TLS

For account/team-scoped self-hosted HTTP edges, a managed route with a verified,
conflict-free custom domain uses that domain as its primary hostname during
certificate bootstrap. Global edges retain the managed hostname. A certificate-ready
alias matching the primary hostname publishes one matcher rule. Domain revocation
withdraws that hostname before forwarding.

Deleting a durable tunnel atomically revokes and quarantines its live domain bindings
and withdraws every durable certificate generation, including wildcard leaves.
Deleting one domain applies the same certificate withdrawal to that binding only.
Encrypted certificate material and edge distribution records remain available to the
existing CA and edge revocation workers; user-owned DNS records are unchanged.

Durable health uses fresh exact edge observations for every active route; a connected
connector alone does not mean ready. Creation and resume finish after this readiness
check, while pause and delete finish after assignment detachment. Completed operations
retain their historical outcome when current health later degrades. Ingress authority
allows the connector protocol’s existing two-minute bound for future issue times;
expiry, the ten-second authority lifetime, and exact resource/identity checks remain strict.

Public route protocol `tls` is opaque TLS pass-through selected only by the
exact SNI hostname. It is available only on public tunnels, uses a plain `tcp`
origin, and shares the server-reserved TLS listener and port across routes and
regions. The managed hostname is always admitted; a custom alias is admitted
only while its exact domain binding is ownership-verified with certificate
strategy `none`. The origin presents and owns the certificate. Wildcards,
missing SNI, HTTP paths/headers, and edge HTTP authentication do not apply.

A public `tcp` or `udp` route takes no domain binding: `POST /v1/tunnels/{id}/domains` answers 400 `hostname_not_available` with
the address that works. A tunnel of such ports answers `stable_endpoint` as `host:port`. The port belongs to the tunnel until its
route is deleted, whatever edge serves it and however often it is paused.

- HTTPS origins use system CA and hostname verification by default. `custom_ca` trusts
  the route's own CA: `ca_pem`, PEM CA certificates (at most 8, 16 KiB), validated on write. Optional
  mTLS is a separate client credential reference and works with any verification mode.
- `tls.server_name` controls SNI and certificate hostname verification. `preserve_host` and
  `host_override` independently control the HTTP Host header. Changing one never changes the
  other implicitly.
- Credential reference fields accept only bounded `keychain`, `credential-manager`,
  `secret-service`, `protected-file`, or `tpm` Paperboat references. Request and response JSON,
  logs, audit metadata, and errors never contain resolved CA, certificate, or private-key bytes.
- `insecure` skips certificate verification. Every accepted change emits a safe warning audit
  event, and a route whose origin is not on loopback shows a warning in tunnel status. It is
  never a default.
- `pinned` trusts exactly one certificate: `pin` is `sha256:` plus the lowercase hex SHA-256 of the
  origin's leaf certificate (DER). A different certificate is refused until the route is re-pinned.
- Origin probes and live streams use the same policy. HTTPS, h2c, and mTLS failures keep the
  previous ready generation active; generation replacement closes old idle origin connections.

### Operator administration

Operator-only account, billing and infrastructure operations are defined in
[OpenAPI](../openapi.json) and the [operator runbook](../runbooks/operator-admin.md).
Every operation requires current operator authority and an audit record.

## Canonical Error Codes

Cross-cutting codes (endpoints also return resource-specific codes):

- `unauthenticated`
- `forbidden`
- `payment_required`
- `github_required`
- `validation_failed`
- `idempotency_conflict`
- `machine_not_ready`
- `provider_unavailable`
- `provider_outcome_unknown`
- `version_conflict`
- `rate_limited`
- `authorization_pending`
- `slow_down`
- `access_denied`
- `expired_token`
- `invalid_grant`
- `invalid_client`
- `invalid_scope`
- `device_request_not_pending`
- `device_request_expired`
- `device_request_consumed`
- `internal_error`

Adding or renaming public codes after approval requires explicit contract approval.

## Private Control-Plane Endpoints

The following endpoints are private service-to-service contracts and are not browser or
CLI APIs:

- `POST /v1/tunnels/{tunnel_id}/connectors/enrollments` and
  `POST /v1/tunnels/{tunnel_id}/connectors/enrollments/exchange` are stable-host-only
  mutations. Both require the renewable `machine_control` bearer credential,
  `X-Paperboat-Machine-Identity`, `X-Paperboat-Machine-Proof`, and `Idempotency-Key`.
  The proof covers the exact method, path, body, and idempotency key. The verified machine
  claims provide the account, user, host, and machine actor; `host_id` must match those
  claims. Browser sessions, cookies, CSRF tokens, and client-session bearers are rejected.
  Issue returns the short-lived single-use enrollment secret only at issuance; exchange
  additionally requires the enrollment credential's signed Ed25519 proof of possession and
  returns only the server-reserved, secret-free activation projection. Exact retries replay
  the original result, while changed bindings fail closed.
- `POST /v1/helper-enrollments` is the one-time credential exchange for an enrolled
  user-owned machine.
- `POST /v1/config/credentials` accepts a machine-control credential, a bounded `{}` JSON
  body, and `X-Paperboat-Machine-Proof`; it returns a short-lived `config_sync` credential
  bound to the active machine assignment, installation generation, and warning revision. Exact operation
  replays return the original credential; conflicting replays return `operation_conflict`.
- `POST /v1/machine-installation-failures` accepts an active helper identity with its exact
  Ed25519 request proof (or the helper enrollment credential) and a strict body of
  `pairing_id`, `helper_id`, `helper_enrollment_id` and the bounded stage
  `artifact_verification|service_install|service_readiness`. It transitions the matching
  `installing|connecting` pairing installation to `failed_retryable`, releases the machine's
  seat and revokes that helper identity and its enrollment grants; it carries no local paths,
  error output, credentials, artifact URLs, or process data. Success returns HTTP 202. A retry
  (`POST /v1/machine-enrollments/{enrollment_id}/retry`) issues new bootstrap material under a
  new generation.
- `GET /v1/trust/revocations` requires the edge-control bearer credential and returns the
  bounded revocation document consumed by tunnel trust snapshots (`jtis`, `environments`,
  `connector_generations`, and `key_ids`).
- `POST /v1/edge/routes/observations` accepts the bounded applied route snapshot from the assigned
  tunnel node. Each item is accepted only when route revision, node ID, and connector
  generation still match current desired ownership; stale observations return
  `version_conflict` and cannot mutate newer intent.
- `POST /v1/edge/private-access/grants` and `POST /v1/edge/private-access/authorize` are the
  edge-only private tunnel authorization boundary. Their exact proof, grant, audience,
  generation, revocation, and non-enumerating denial contract is documented in
  [private-access.md](private-access.md).
These endpoints never return repository/provider secrets. Assignment replacement, consent
revocation, helper replacement, and environment revocation invalidate subsequent credential
use through the snapshot document.

## Operation support reference

User-facing failures use one `support_reference` (`support_` plus a canonical lowercase UUIDv4).
Clients carry it in `Support-Reference` on PB control requests and reuse it through retries;
the server returns it in the response header and error envelope. Request IDs and Sentry
event IDs remain internal mappings. The audited staff lookup and account-safe status APIs,
privacy policy, reporting configuration and retention are documented in
[support references](../runbooks/support-references.md).

### Installed machine runtime carrier

`POST /v1/runtime/carrier-attachment` authenticates the existing renewable machine
identity and exact request proof. Its body contains `operation_id`, `process_id`,
`worker_generation`, `installation_generation`, and `runtime_listen_port`. It may include
`edge_preference` with measured primary and secondary node IDs/process epochs, and
`active_edge_node_id`/`active_edge_process_epoch` to promote a connected standby.
Both generations must match
the enrolled machine; `process_id` fences overlapping processes and is not authority.
Managed runtime hostnames use managed edges that receive the platform certificate;
customer self-hosted edges are excluded from selection and live route authority.
The account tunnel pool policy still applies, so a self-hosted-only policy does not
silently fall back to a managed edge.
The server derives the existing runtime route. The machine uses its own configured
loopback listener as the forwarding target; the server records its selected port
for diagnostics. The response
is `{data: {schema: "paperboat.runtime-carrier/v1", binding, attachment_generation,
config_content_hash, edge_endpoints, hostname, route_kind, route_revision,
expires_at, backup, edge_candidates, active_edge_node_id,
active_edge_process_epoch}}` (plus `edge_address`, where the server verified that a workspace's own edge answers: it is dialed
before the host of `edge_endpoints`, which TLS verifies; and `endpoints_served` and `tunnel_endpoints_served` when every
edge of the attachment serves endpoint and tunnel routes on these carriers). `backup` is a second complete admission when a
separate eligible failure domain exists. Candidates are bounded to 32 and
carry probe addresses only; the carrier still authenticates its exact edge.
`binding` carries the account/machine, carrier identity,
installation/process/config/route generations, current edge process, pinned edge
certificate and current machine public key/thumbprint. Existing wire fields
`machine_identity_public_key` and `machine_identity_thumbprint` remain explicit.
The unsigned carrier admission has a dedicated 10-minute default lifetime, independent
of `cli_auth.mint_proof_lifetime`. A healthy host rechecks at most every 5 minutes
(or half the remaining admission lifetime, whichever is sooner). Unchanged bindings
reuse the stored admission until half its lifetime remains, then renew it while retaining
their carrier sessions. This expiry bounds the dial handshake; machine, route and edge
liveness checks continue to withdraw eligibility independently of it. It connects both admitted edges but opens terminal output
only on the server-confirmed active edge. An active change requires a fresh ready
observation for the requested exact node and process epoch. The previous output
publication closes, so browser clients obtain a new ticket and screen checkpoint.
Neither the server admission nor the edge snapshot carries
a local target.

`POST /v1/edge/runtime/carrier-admissions` takes `edge_node_id` and
`process_epoch`, authenticated to that exact registered node process, and returns
`{schema: "paperboat.runtime-carrier/v1", complete: true, admissions: [...]}`. It is a complete
snapshot bounded to 4096 items and 16 MiB; overflow fails closed.
`POST /v1/edge/runtime/carrier-observations` adds `observations` containing
`route_id`, `attachment_generation`, `session_id`, and `ready`. The entire batch
must match current bindings. Only an authenticated actual carrier observation
admits a route. A standby observation cannot alter active browser routing.
`ready:false` on the active edge withdraws immediately; readiness expires after 30
seconds without observation. Machine revocation, generation/key changes, edge
replacement, route replacement and admission expiry withdraw eligibility even
if older control-route observations still exist. Error codes distinguish invalid
requests, stale bindings and retryable runtime-carrier unavailability.

Tunnel viewer authority uses a dedicated access revision when the tunnel has no saved browser policy. Route, name, and lifetime edits advance the resource revision without revoking unchanged access. Native access-mode changes advance the access revision, including changes back to a previous mode. Edge assignments only include routes present in their exact immutable configuration snapshot.

Canonical edge publication reports `prepared` after exact carrier, origin and local TLS readiness. This grants only the exact staged assignment's ingress authority and does not mark health or operations ready. The edge then publishes its local matcher and confirms `ready`; only that observation promotes the assignment and completes readiness. Failed confirmation retains the published prepared assignment and retries the same tuple. Route removal with remaining routes waits for their usable publication, not only host configuration activation.

Native account bootstrap uses `POST /v1/config-repositories/{repository_id}/read-access`
with optional `{ "url": "credential-free-machine-alias" }` for custom Git only and
`machines:read` bearer scope. It requires exact active repository ownership, checks
repository version again after issuance, and grants only `repository_contents_read`.
It does not authorize machine filesystem access, publish, or bypass mapped-root consent.
The response is never cached; client access expires within five minutes (provider
credential expiration remains provider-authoritative). GitHub returns its scoped read
token for the registered HTTPS endpoint; custom Git returns no provider secrets.
The browser proxy must not expose this native credential endpoint.


### Terminal browser sharing and code joins (v1)

Account access uses `GET/PUT /v1/terminal-sessions/{session_id}/browser-access-policy`.
Audiences are `owner`, `specific_emails`, and `team`. A single bounded `allowed_emails`
list accepts exact verified account emails and `*@company.com` patterns; only that
exact domain matches, never `sub.company.com`, partial local wildcards, or wildcard
subdomains. `interactive_emails` remains exact addresses only, covered by the viewer
list and explicitly confirmed when added. A browser team policy is an explicit grant
for this terminal to an active paid team the owner belongs to; both owner and viewer
membership and team state are checked currently. It creates no native machine or
terminal grants. The owner retains account access under every policy.

Code access is independent: owner-only `GET/PUT /v1/terminal-sessions/{session_id}/code-access`.
The default state is disabled, viewer, generation 0. PUT carries `expected_generation`,
`enabled`, `role`, `expires_in_seconds` (3600, 28800, or 86400 when enabled), `reset`,
and `confirm_interactive_access`. Activation/reset returns a random 12-character
code once; GET never returns it. Only a terminal-bound hash, keyed with the server's key, is stored. Control requires
explicit confirmation; code guests never receive owner authority. The expiry only stops
new people from joining: `enabled` is then false, and connected guests stay until the
owner resets or stops the code, removes them, or the terminal ends. Owner GET lists the
guest sessions (display name and expiry, at most the shared-terminal viewer cap): while
the code is open the ones who may connect, after its expiry the ones still connected.
`PUT /v1/terminal-sessions/{session_id}/participants/{account_id}/role` lets the owner have one person who has access,
a guest of the code included, type or only watch. It changes every share that lets them in; their connection ends at
once and returns with the new role. The access policy's decision and an expired guest refuse it. Lowering anybody makes
the code watch only for new guests; guests who are in keep their role. Removing somebody (`.../remove`) excludes them from
the team's share, takes their address off the browser share and ends the code for new people, while everybody else stays;
a browser share for a whole team or domain refuses it and is named.
Reset/stop deletes these sessions and their tickets without changing account policy;
so does ending the terminal's sharing (`pb session unshare`).

The shared dashboard link is `/terminal/{session_id}`, outside the signed-in dashboard.
`GET /v1/terminal-sessions/{session_id}/browser-session` tries current account access
first, then an exact-terminal guest cookie, and returns only authorized terminal metadata
plus `access_method: account|code`. Denial reveals neither existence nor settings.
`POST /v1/terminal-sessions/{session_id}/code-join` accepts a code and a 1–64-character
display name without requiring an account; from a browser the exact trusted Origin is mandatory.
Somebody signed in is shown under their account's display name, marked `signed_in`, and stays a guest.
It issues a cryptographic 256-bit guest bearer in a terminal-specific
`__Host-pb-terminal-<id>` Secure, HttpOnly, SameSite=Strict cookie on Path=/, expiring
with code access. pb posts only the code, with its person's own bearer sign-in (scope `machines:connect`) and
neither Origin nor cookies: the guest is named after the account and the bearer comes back as `guest_token` in the
body. API tokens, recipes and agents get `403 pb_sign_in_required`; a bearer beside an Origin or cookies gets
`403 origin_failed`. Neither the cookie nor `guest_token` is ever accepted as an account login, inventory,
native access, or another terminal's authority. Codes and bearers must not enter
URLs, logs, browser persistent storage, or diagnostics. Joining includes recent
terminal output/current screen, which may contain secrets.

`POST /v1/terminal-sessions/{session_id}/guest-browser-ticket` requires that guest
cookie and exact trusted Origin, or from pb its person's bearer sign-in and `guest_token` in the body. It retains the existing 30-second single-use E2EE
ticket, ephemeral browser public-key binding, exact edge/runtime/process fences,
and eight-pending-tickets/session limit. Ticket identities have mutually exclusive
browser-sign-in, pb-sign-in or guest-session foreign-key branches; pb's only watches or types. Browser-only runtime credential
`subject`, `user_id`, and `account_id` bind the opaque guest principal ID for guests;
this does not create or impersonate an account. Guests receive only `terminal:view`
or explicitly enabled `terminal:control`, never `terminal:operate`. The control plane
reauthorizes active connections every two seconds and fails closed on failed/expired
checks; edge watchdog/check latency also bounds withdrawal. Existing account ticket
authentication and CSRF are unchanged. Direct shared-terminal joins remain account-only.

Both browser-ticket routes refuse with a code the console branches on (never the status alone):
`pb_sign_in_required`, `insufficient_scope` and `origin_failed` (403, a bearer that may not ask),
`terminal_session_not_found` (404, only "not yours or doesn't exist"), `terminal_session_closed` (409, the
owner's terminal has ended), `machine_edge_unavailable` (409, the machine has no connected edge route; it
reconnects on its own), `too_many_pending_tickets` (429 with `Retry-After`, the browser holds the most
unredeemed tickets it may; they lapse after 30 seconds) and `unauthenticated` (401, the browser sign-in has
ended). A caller never retries a 404 or 409 in a loop.

Code admission is bounded to 120 attempts/minute and the shared-terminal viewer cap of
unexpired guest identities per terminal (the plan's, 50 to start with), serialized in PostgreSQL across server processes. Rate limits return
429 with `Retry-After: 60`; capacity returns 409 with guidance to reset access.
Normal code expiry choices support a small collaboration session through a full
workday, with an explicit 24-hour maximum rather than permanent guest authority.

## Discovery pages and filters

Every list answers one shape (`shared/paging`): the rows in `items`; `total` where the server counts the list; for a
list read by cursor `next_cursor` (absent on the last page), for a list with page numbers
`pagination: {limit, offset, total, next_offset}` (`next_offset` null at the end). `limit` is 1–200 (default 50);
`cursor` is opaque, bound to the list and its owner, and refused elsewhere. Customer inventories select only authorized
resources in the selected workspace, apply filters before limiting the page, and use a stable ID tie-break. Config
sync summary state covers the full filtered inventory. Admission-bounded teams, workspaces, favorites, and environment
scope documents remain complete snapshots.

Text `q`, one domain `state`, and `owner=mine|shared|<account_id>` select within current
resource authority, never expand it. Team Inbox also takes `state=transfer`: the files on their way or kept for an
offline computer. Terminal inventories also support `closed=true|false`.
Inbox `owner=mine` means recipient and `owner=shared` means sender. Machine and terminal
inventories interpret `mine` as owned and `shared` as granted; exact account IDs remain
subject to the same authorization predicate. Invalid values and repeated parameters fail
with `invalid_inventory_query` rather than being silently ignored.

Tunnel inventories retain `items,next_cursor`; cursors bind account, workspace,
and `q/state/owner` filters. A temporary tunnel's `lease.state` uses `allocating`, `connecting`, `ready`,
`origin_unavailable` (attached with a ready edge, but the local app is not running),
`owner_disconnected`, `expired`, `stopped`. The `state` filter accepts every value except
`origin_unavailable` and also `active` (every temporary tunnel that has not ended: `allocating`,
`connecting`, `ready`, `origin_unavailable`) and `ended` (`owner_disconnected`, `expired`,
`stopped`); `machine_id` filters to one owner machine. `owner_disconnected` is terminal after the owner reconnect
grace expires: its allocation and edge are released, renewal is refused, and it remains
available in history or via its explicit state filter. A still-owned lease awaiting
allocation or reconnect remains active. Tunnel state
filters use desired state `active`, `paused`, `deleted`. Temporary tunnel reads include `lease.route_id`
when a current ready carrier route is available.
GitHub repositories and config repository candidates use `items,next_cursor`, with default
limit 50 and maximum 200. Candidates filter private repositories at the provider before
paging; their opaque cursor binds account, limit, and private visibility. Provider access is
checked on every page and immutable repository reads use the provider ID directly.

`GET /v1/config-repositories/{repository_id}` reads the exact active owned repository.
`GET /v1/team-invitations` and `GET /v1/teams/{team_id}/invitations` return authorized
`items,pagination`, supporting `q/state/owner`; states are `pending`, `accepted`, `cancelled`,
`expired`. Recipients and current team administrators can read
`GET /v1/team-invitations/{invitation_id}`; no invitation code or secret is disclosed.
Recipients decline using `POST /v1/team-invitations/{invitation_id}/decline` with
`{operation_id}`; replay rechecks the current recipient before returning the saved result.
Team creation accepts an optional bounded `name`; rename uses the existing team mutation
with `{operation_id,expected_generation,action:"rename",name}`. Existing unnamed teams
project their slug as their name.

Self-hosted installation discovery uses `GET /v1/selfhost/installations`: `data.items`, `data.pagination` with `limit`,
`offset`, `total` and nullable `next_offset`, `data.next_cursor`, and `data.counts` with complete filtered `ready`,
`enrolled`, and `pending` totals. Limit defaults to 50, maximum 200; offset is
0–2147483647. Exact `scope_kind`/`scope_id` authorize discovery; omission lists all
currently visible installations. `workspace` is not accepted. Optional filters
are `q` (literal case-insensitive substring of name, endpoint host, installation
ID or node ID, valid UTF-8 at most 160 bytes, no NUL), `capability=relay|tunnel`,
`enrollment_state=pending|enrolled`, and `ready=true|false`. Unknown and duplicate
parameters are rejected. Filters apply before pagination; count and page share
one database snapshot, ordered by name, capability, installation ID. Enrollment
and pool-policy responses remain bounded atomic documents.
`GET /v1/selfhost/installations/{installationID}` returns one exact current
installation in `data`, with no query parameters. Absent or invisible records
return 404.

A workspace's own server is one machine with both roles, each an installation: `GET /v1/selfhost/servers`,
`GET|PATCH|DELETE /v1/selfhost/servers/{serverID}`, and `POST .../update` and `.../port-check`. `PATCH` takes `id`, `name`,
`tunnels` and `relay`; a role that is turned off drains first and pbh stops it at `until`. `POST /v1/selfhost/joins` with
`region`, `node_id` and `name` returns the install command once. `node_id` is without the region (`mumbai-1`): the region's
`node_prefix`, a dash and it are the full ID (`eu-mumbai-1`), which stays when the
region is renamed. The command's token is stored as a hash, is for one server and one hour, and
`GET /v1/selfhost/joins/{joinID}` follows it. pbh uses it at `POST /v1/selfhost/join`, where the right of whoever made it is
checked again. All but the last need a browser session.

One server can serve several accounts and teams. `POST /v1/selfhost/servers/{serverID}/share-code` makes a code that works once,
`POST /v1/selfhost/share-codes/inspect` says whether a workspace can use it, and `POST /v1/selfhost/shared-servers` with `code`,
`region`, `node_id` and `name` gives the workspace that server in `region`, one of its own regions. Name, region, ID,
`created_at` (when the workspace added it), `tunnels`, `relay` and removing it are each workspace's own, and none learns the
others'; address, ports, version, updates and whether it is online are the server's.

The nodes for everyone work the same way for operators, under `/v1/admin/selfhost/servers`, `/joins` and `/ports`: reads need
`operations`, changes `admin`, with `Operator-Target` (the region of a new node, otherwise the server ID). `node_ids` names
their entries in `/v1/admin/nodes`. The region must exist and be turned on. Such a node gets its DNS name and domains with its
command and is added only once its ports answer: until then the join's `failure` and `ports` say what is closed. Turning tunnels
off or removing a node is refused with `last_serving_edge` when a region that is on would be left without one.

Removing a server revokes its installations' runtime authority and scope eligibility. It retires the physical node
and signing keys only when no active installation still owns that node. The current scoped
installation model does not expose an independent pairing detach operation.

`GET /v1/usage` requires the selected workspace's read authority and RFC3339 `start` and
`end` within the existing 90-day window. Resource groups use `limit` (default 50, maximum
200) and `offset`, with `pagination:{limit,offset,total,next_offset}`. Every resource has
`path_pagination` in the same shape; `path_limit` defaults to and cannot exceed 32, and
`path_offset` continues its paths. Totals and series cover all matching measurements,
independently of both pages. Group ordering is kind, ID, route ID, then machine ID; paths
order by mode, hosting, then node ID. Filters include `actor_account_id`, `resource_kind`, `resource_id`,
`mode`, and `hosting`. An absent `resource_route_id` or `machine_id` includes all values;
an explicitly empty value selects the empty value exactly. Invalid, unsupported, or
repeated query parameters are rejected. Exhausted path pages preserve the resource and
its totals. Every group and path is reachable by continuation; the response has no
truncation flag.

`GET /v1/environment/layers` discovers the account's ENV-capable registered machines that
need a host layer for the selected workspace. It returns `{items:[{recipient_account,
machine_id,installation_generation,host_key_generation,host_public,delivery_generation,
document_id,fence_generation}],pagination:{limit,offset,total,next_offset}}`. `limit` defaults
to 50 and is bounded to 1–200; `offset` is nonnegative. Optional `state` accepts `pending`
(the default) or `ready`, and `owner_kind`, `owner_id` and `machine_id` narrow the source
layer; filters apply before paging. `workspace_id`, when sent, must equal the selected
workspace. Invalid, unsupported, and repeated query parameters are rejected with
`invalid_inventory_query`. No plaintext values, selection names, or ciphertext are returned by
the collection. `PUT /v1/environment/layers/{machine_id}` publishes one signed encrypted layer
envelope (`operation_id`, `envelope`; at most 512 KiB of JSON) for that machine, and
`GET /v1/environment/layers/{machine_id}` returns the machine's layer context (recipient,
`workspace_id`, `actor_account_id`, and `layers`).

Each layer delivery carries `state` (`ready` means current-generation ciphertext is published
with the current fence; it does not assert that an offline host has applied it),
`observation:null|{...,
host_recipient_key_id,observation_seq,state,error_code,observed_at}` and `applied:boolean`.
The host reports its observations with `POST /v1/environment/hosts/{machine_id}/layer-observations`
(machine-control identity and request proof only; at most 128 observations of at most 4096
bytes each). `applied` is true only when the stored observation has state `applied` and
matches the exact current recipient key, delivery generation, document ID, and fence. An old
applied report remains visible with `applied:false` after publication or authority changes.
These fields contain no ENV values or file payloads.

After a Personal vault total-loss reset, an active Team owner can still read the
signed encrypted Team predecessor and its persisted historical writer public key
through Team metadata to prepare confirmed total-loss Team replacement. This does
not restore the old key grant or authorize ordinary scope reads, writes or host
publication. Other members retain current-epoch fencing.

Team ENV metadata includes `entitled`, reflecting the Team's current active
subscription. Initialization saves the encrypted scope and current owner key grant;
it does not activate paid Team benefits. Scope reads/writes and host publication
from that scope require entitlement in addition to exact active ENV grants and
current key epochs. An otherwise authorized caller receives HTTP 403
`team_entitlement_required` with an action to activate the Team subscription in
Billing. Missing/revoked membership or grants retain the ordinary forbidden response.
