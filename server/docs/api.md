# Paperboat Server API

The API is contract-first. Its schemas are maintained in
[`docs/openapi.json`](openapi.json); CI extracts registered methods and paths from the
router and requires matching OpenAPI operations. Focused contract tests additionally
verify authentication and important request and response schemas.

This API is the control-plane contract for dashboard and CLI clients. It authorizes,
meters, and orchestrates resources; it does not proxy terminal, tunnel, or WebSocket
data.

## Response Envelope

Success:

```json
{
  "data": {}
}
```

Error:

```json
{
  "error": {
    "code": "machine_not_ready",
    "message": "Machine is not ready for connection.",
    "support_reference": "support_550e8400-e29b-41d4-a716-446655440000",
    "request_id": "req_...",
    "details": {}
  }
}
```

Every response includes a `Request-Id` header. Browser writes use the session cookie
plus CSRF protection. Mutations use the idempotency and expected-generation/ETag
requirements of their current operation in [OpenAPI](openapi.json).

While the server is in maintenance, every path except the operator, health, node update and
signed release ones answers `503` with the code `maintenance` and `Retry-After` (60 to 180
seconds, different each time). `details` holds the operator's `text` and the `expected_end`,
when there are any. The answer comes before sign-in and says nothing about the caller: keep
sessions, machines and saved access, and ask again.

Tunnel v1 responses also include `Correlation-Id`. Their typed errors add
component, outcome certainty, retryability, and a safe repair action. Every create uses
`Idempotency-Key`; mutable-resource writes use a strong ETag and require `If-Match` when
a stale write could overwrite another actor. Lists use bounded keyset pagination and
events resume from an opaque account-and-resource-bound cursor.

`GET /v1/operations/{operation_id}` returns typed long-running progress. Safe pending
work can be canceled with idempotent `DELETE /v1/operations/{operation_id}`. Work that
has crossed its cancellation boundary returns `operation_not_cancellable` without
claiming that its outcome is known.

## Dashboard and CLI access

Incoming services are governed by the access policy (`/v1/workspaces/{ws}/policy`; a deny rule turns a service off on a machine);
Incoming services are governed by `/v1/machines/{machine_id}/capabilities`;
every machine can still initiate authorized outgoing access. Enrollment installs one
runtime with incoming terminal/exec, managed SSH, file receiving and tunnel
capabilities enabled by default.

CLI sign-in uses the device authorization and rotating client-session contract in
[CLI authorization](contracts/cli-authorization.md). Machine reads require
`machines:read`; native connection descriptors and readiness require `machines:connect`.
`GET /v1/machines` lists the account's signed-in app machines alongside its computers in the personal
workspace; an app machine carries `app`, and a route that needs a terminal, command, port or
tunnel answers 409 `machine_is_an_app` for one.
Browser approval and dashboard installation tokens are approval methods for the same
CLI session authority, token policy, refresh and revocation system. Installation
bootstrap retains its machine setup behavior; interactive CLI login uses browser approval.
Browser cookies are not CLI credentials. Dashboard logout revokes its browser session;
CLI logout uses `/v1/auth/token/revoke`. Account suspension and client revocation fence
current access and propagate revocation to affected runtime sessions.

GitHub linking is optional configuration-repository authorization. Current repository
operations and machine settings (HuJSON) are defined in [configuration sync](contracts/config-sync.md).
Personal and team subscriptions use the workspace billing API described below.
The registered operations and request/response schemas are maintained in
[OpenAPI](openapi.json), with [HTTP contracts](contracts/http-api.md) describing resource
ownership, readiness, authorization and recovery.

## Tunnel Browser Viewer Policies

`GET|PUT /v1/browser-access/policies/{resource_kind}/{resource_id}` manages
who may open a tunnel in a browser: one policy that every web route of it follows, also one added later. Writes require the owner or
authorized resource manager and `expected_generation` (use `0` for the first save), from a
browser session with CSRF protection or a `pb` sign-in with the
`tunnels:write` scope (reads: `tunnels:read`). API tokens, `pb` sessions made from one and recipes are refused
(`403 viewer_policy_needs_person`); they can close a tunnel with its `access_mode`.
Audiences are `owner`, `team`, `specific_emails`, `email_domain`, or `public`; owners
always retain access. A tunnel with `access_mode` `team` takes none: its members' grants say who opens it. An `allowed_emails` entry of `specific_emails` is an exact address or
`*@domain`, which admits every address at exactly that domain (never a subdomain). The
domain has at least two labels, a bare `*` is refused, and a list holds 1 to 100 entries.
Team viewers must be current direct members of the selected team. Email and domain viewers
need a verified current WorkOS email. The policy grants browser viewing only: private
access from a machine (`pb access`) stays with the account that owns the resource.

A private HTTP tunnel takes `owner`, `specific_emails` or
`email_domain`; `public` and `team` are refused with `409 native_access_widening_denied`.
When a team owns it, or owns its machine, a listed viewer must also have that team's access
to it, so the list only narrows. A team resource takes only `owner`. A machine service opened by its address has no viewer policy.

A public HTTP tunnel with a saved list is open to its owner and the people on the list only, on
every plan: every request, a page or not, needs one of them signed in, or an access key. A request with neither gets `401`
(a browser page load starts the sign-in); only a CORS preflight passes, and its answer has no body. On the Free plan, on
Paperboat's edges, this holds without a list as well (its owner only), and `public` is refused with
`409 browser_public_needs_pro`. A public tunnel on a paid plan takes `specific_emails`, `email_domain` or `public`.

### Access keys

A script, app or webhook sender uses a web tunnel that is not open to anyone with an access key, without a
sign-in: `GET` and `POST /v1/tunnels/{tunnel_id}/access-keys`, `DELETE /v1/tunnels/{tunnel_id}/access-keys/{key_id}`. They need the right to change who can open the link. `POST` takes a `name` and
answers the `secret` once; only its hash is stored. Agents, API tokens and recipes can list and delete keys where their
scope allows it, never create one (`403 access_key_needs_person`). A link has at most 10 keys.

The key goes in the header `Paperboat-Access-Token`, or in the link as `?paperboat-access-token=` for senders that cannot
set headers. The edge removes both before the app, the inspector or a log sees them, and leaves the rest of the query as it
was. A key in the header opens everything, pages too. A key in the link opens API calls, WebSockets, event streams and
downloads, never a page in a browser: that signs in, and the browser is sent to the same address without the key. The app
gets no visitor assertion.

A key works in every access mode that is not open to anyone. It ends when it is deleted, when its link ends, and when the
person who made it can no longer manage the link (`stopped` in the list): within 10 seconds, requests it opened that are
still running end and new ones are refused. A temporary tunnel made permanent keeps its keys.

`pb tunnel --allow` and `pb tunnel create --allow` create the resource private and then save
this policy, so it is open to nobody but its owner until the list is in place.

Changes revoke existing browser sessions on every route. Setting `access_mode` on the tunnel (`PATCH`), even to the
mode it has, ends the policy: `private` leaves its owner, `team` its team, `public` anyone. The saved tunnel policy reports
`serving_state`: `fencing` while an old public edge grant can still be used, `pending`
while a web route awaits a ready edge assignment, and `ready` once every web route is served. `PUT` returns `202` with `Retry-After: 1` while
serving is not ready; clients should reload the policy until it reports `ready`.
Unsupported edge transitions return `409 edge_policy_transition_required` without saving.
Other stale-generation or owner changes also return `409` and require reloading the policy.

## Creating and Opening Up Tunnels

A tunnel lasts until it is deleted. With a `lease` in `POST /v1/tunnels` it is temporary: it serves one web address that
Paperboat picks, it lives as long as the session of its machine that the `lease` names keeps renewing it
(`POST /v1/tunnel-lease-renewals`), and at most until its `expires_at`. `POST /v1/tunnels/{tunnel_id}/make-permanent` takes
the end off and keeps the address, access, keys and domains. `GET /v1/tunnels` lists both kinds; `lifetime=temporary` or
`lifetime=lasting` lists one.

A create without `access_mode` takes the workspace's default: its policy file's `default_access`,
or public. `GET /v1/workspaces` names it.

`POST /v1/machines/{machine_id}/config-assignment/start` starts config sync from the web console (a browser session
only), or changes its repository or direction. The machine must be the caller's own, online, and one they may open a
terminal on; it works out the configuration with its own file, and nothing is queued for an offline machine.

`POST /v1/machines/{machine_id}/tunnels` creates a tunnel from the web console (a browser session
with CSRF protection; no API tokens). `POST /v1/tunnels` still takes only a machine's own signed
request, so the server asks the machine to send one: the machine must be the caller's own enrolment,
online, and allowed to publish in the workspace the body names. It gets a credential that lives 90
seconds, works once, and is bound to the machine, the person and the hash of the body. A refusal of
the machine's request is answered as it was; `409 machine_offline` and `503 machine_unreachable`
mean nothing answered. A repeat with the same `Idempotency-Key` answers the same tunnel.

`PATCH /v1/tunnels/{tunnel_id}` with `access_mode` changes who can open a running temporary tunnel. Its
address stays; the list of people and every browser session end, access keys keep working, and open connections
close. Only the tunnel's own account may open it to more people (`403 tunnel_owner_required`);
someone who manages it may make it private.

## Terminal Sessions

Each terminal-capable user machine has durable terminal sessions. Automatic names use
three independently random words from the shared disjoint 64-word lists and skip
retained names across the owner’s machines. Names and opaque session IDs are stable
identifiers. 
`POST /v1/machines/{machine_id}/connection-descriptor` accepts
`source_machine_id` plus either `terminal_session_id` or
`create_session: {name, idempotency_key, client_starts?}`. Create-and-connect returns the
created durable session and descriptor together. The server never learns the folder: with
`client_starts` the client starts the shell itself in the folder it chose, and the server's own
start waits a minute. Without it the shell starts in the machine's workspace root. The host
validates directory existence at launch and never substitutes another directory on failure. Authorized source and target may be the same enrolled
machine; normal CLI authentication and exact resource authorization still apply.

`GET /v1/machines/{machine_id}/connection-readiness` accepts the same optional
`terminal_session_id` query parameter. CLI readiness polls and the final descriptor
re-broker therefore retain the selected session rather than reverting to `default`.

- `GET /v1/machines/{machine_id}/terminal-sessions` requires `machines:read` and accepts
  `limit` (1-200) and `offset`.
- `POST /v1/machines/{machine_id}/terminal-sessions` requires `machines:connect`, an
  `Idempotency-Key`, and an optional `{ "name": "api" }` body.
- `PATCH /v1/machines/{machine_id}/terminal-sessions/{session_id}` accepts
  `{ "name": "api-debugging" }`; only the session owner may rename it. The reserved
  default name cannot change. Renaming preserves the session ID and running process.
- `POST /v1/machines/{id}/offline-terminal-sessions` is the host's own registration of the same sessions (machine
  credential and signed proof, body `{session_id, account_id}`): the host registers every offline-created session
  itself once Paperboat answers, so none stays unlisted because the client that opened it left early.
- `POST /v1/machines/{machine_id}/terminal-sessions/{session_id}/adopt` registers a session the machine
  started while the client could not reach Paperboat (id `terminal_offline_*`); the machine must be online
  and know it. It is then listed and closed like any other; repeating the call returns the same session.
- `POST /v1/machines/{machine_id}/terminal-sessions/{session_id}/close` and `DELETE ...`
  apply helper work when the runtime is reachable. Delete is allowed only after the server
  has confirmed the process is closed; otherwise it returns `409 terminal_session_not_closed`
  and asks the owner to close and retry. `200` means helper work applied immediately; `202`
  means it remains pending.

Owner terminal inventories count and select durable records in one database snapshot,
so concurrent creation or deletion cannot produce contradictory pagination. Live runtime
metadata is fetched afterward and may be unavailable without hiding the selected record.

Session list records contain `id`, editable `name`, terminal-host `machine`, `state`,
`last_active_at`, `created_at`, `updated_at`, and optional `expires_at`. Open sessions omit
`expires_at`; once a non-default close is confirmed, it is 30 days after that close. Expired
closed rows are hidden and a host record-deletion operation is queued in bounded worker batches.
The operation remains pending while the host is offline. State is `running` when the host reported
the process alive, `closed` for an ended process, and `unavailable` when its machine does not
report it. The title, the folders, the foreground program and who is attached are not here: see
`POST /v1/terminal-sessions/details`.

Recent replay output is persisted and byte-bounded by the paired CLI host while a terminal runs.
The updated host clears that output when the process closes or exits, and on recovery of an
already ended process. `expires_at` is the server metadata expiry; output is not intentionally
kept until that date. An offline or older host may retain its prior output until the updated
agent reconnects. The reserved default session has no `expires_at` and keeps its stable ID;
closing it clears output without deleting that identity.

Terminal browser access is configured separately for one exact terminal session. The default
`owner` audience keeps access with its owner. `team` gives current members of the already-bound,
entitled team browser viewing; this policy cannot move a terminal to another team. `specific_emails`
and `email_domain` require the current verified WorkOS email on the signed-in Paperboat account.
Domain matching is exact after `@`, so `person@company.com` matches `company.com`, but neither
`person@sub.company.com` nor `person@notcompany.com` does. Terminal policies do not support public
access or wildcard addresses. These browser grants do not create team membership, machine grants,
ENV access, SSH, or native terminal access.

View is the default role. `interactive_emails` grants terminal input only to those exact verified
addresses; it cannot be granted to a whole email domain. Adding an interactive address requires
`confirm_interactive_access: true`. A browser policy generation advances on changes so gateways
can revoke existing attachments; the browser gateway rechecks authorization every two seconds.

`GET /v1/terminal-sessions` and the exact session detail include terminals shared through
current browser email, domain, or team policy. `browser_only: true` means the reported role
applies only to that terminal through the edge, in the console and in `pb session join`; it grants no direct
connection and no machine access. Catalog
entries use the same current verified-email decision as browser stream admission.

Lists hold what the server knows: name, machine, state and sharing. What a terminal shows (title, current folder,
foreground program, size) and who is attached only its machine says, and only to the viewer, end-to-end encrypted.
`POST /v1/terminal-sessions/details` with `{ "session_ids": [...] }` signs one-minute grants for the caller's own
client to ask; pb and the app ask over a native stream, the console over its machine channel. API tokens and cloud MCP
clients get no grants. `POST /v1/team-inbox/files` with `{ "request_ids": [...] }` does the same for the file names of
sends: a request holds only the sealed list, the number of files and their size.

- `GET /v1/terminal-sessions/{session_id}/browser-access-policy` requires an owner browser session.
- `PUT /v1/terminal-sessions/{session_id}/browser-access-policy` requires an owner browser session
  and CSRF token. It replaces the full policy and requires `expected_generation`; stale updates
  return `409 terminal_access_policy_changed`. Email lists are limited to 100 exact addresses.

`POST /v1/terminal-sessions/{session_id}/browser-ticket` requires a WorkOS-backed browser
session, CSRF token, an allowed Origin, and a canonical SHA-256 SPKI digest of the
browser's new in-memory Ed25519 TLS key. It returns one single-use ticket, the browser
stream URL, current role, machine and owner IDs, and the machine's current public
transport signing key. The authenticated control plane authorizes this key; the
browser verifies its fingerprint locally before opening the encrypted stream.

pb asks for the same ticket with its person's own bearer sign-in instead (scope `machines:connect`; no Origin, no
cookies), only for a terminal shared with them. API tokens, recipes and agents get `403`. Signing out of pb ends the
attachment. With a join code pb posts `{ "code": … }` to `code-join`, gets a `guest_token` in place of the browser's
cookie and sends it to `guest-browser-ticket`; such an attachment ends with the code, like a guest's in the browser, not when pb signs out.
pb keeps the token only in memory, so it is gone with the command; the server accepts it until the code's expiry, or
until the owner resets or stops the code or removes the guest.

The returned URL is `wss://<machine runtime hostname>/v1/browser-terminal`. Any managed
edge accepts it and forwards the connection to the edge holding the machine's carrier.
The ticket stays single-use with a 30 s lifetime. The browser offers `paperboat.browser-terminal.e2ee.v1` and the ticket
subprotocol. The edge sends that ticket over its node-authenticated control
connection; the control plane consumes it once, checks the exact edge node and
process, current policy and host process generation, and returns a host credential
bound to the browser's TLS key. Only the edge forwards terminal bytes to the host.
The browser verifies the machine certificate under the authorized machine key
and negotiates inner TLS 1.3 with the machine. Commands, output, resize,
acknowledgements, and replay stay encrypted across the edge. The control plane
checks the browser session and resource policy throughout the attachment; loss of
fresh authorization or a changed grant disconnects it. The host validates the
browser certificate key and enforces View versus Interact permissions. A new
attachment uses a new browser key and ticket.

- `GET /.well-known/jwks.json`
- `GET /v1/client-configuration` returns server-owned URLs used by unauthenticated clients.
- `GET /v1/schemas/{name}` returns the JSON Schema of the `policy`, `recipe` or `config-sync` file, for editors and agents.
- `POST /v1/auth/device/authorize`
- `POST /v1/auth/device/token`
- `POST /v1/auth/token/refresh`
- `POST /v1/auth/token/revoke`
- `GET /v1/auth/cli-client-sessions`
- `DELETE /v1/auth/cli-client-sessions/{cli_client_session_id}`
- `POST /v1/machines/{machine_id}/connection-descriptor`
- `GET /v1/machines/{machine_id}/connection-readiness`
- `POST /v1/sends/prepare`
- `GET /v1/terminal-sessions/{session_id}/browser-access-policy`
- `PUT /v1/terminal-sessions/{session_id}/browser-access-policy`

Native connection descriptors are short-lived and bound to the authorized machine,
resource and current installation generation. Readiness reports a usable target;
pending reconciliation is retryable and does not authorize an unrelated target.

`POST /v1/sends/prepare` folds the small-file `pb send` setup into one call:
it takes the destination machine ID (alias resolution is the client's), defaults an empty `transfer_mode` from the sender's account
preferences, creates the Team Inbox request, and mints the file-transfer
descriptor inline when the request is approved or needs no approval. Approved
and no-approval sends return `201` with the descriptor; manual-approval sends
return `202` with a null descriptor (poll
`GET /v1/team-inbox/requests/{request_id}`, then mint through the existing
descriptor route). Stored sends return `202` with `stored:true` and a null
descriptor. The `operation_id` idempotency key makes byte-identical retries
return the same request. It needs the descriptor's `machines:connect` bearer
scope and is refused for recipe sessions, like the inbox route it folds. A scoped
API token may send from the machine it signed in on to its creator's own machines
its scope gives `files` on, never to a teammate. A send to a teammate carries its file list sealed (`sealed_manifest`,
`sealed_keys`), one to an own machine only `file_count` and `total_bytes`; error codes are the inbox and descriptor routes' own codes,
except that an offline destination answers `409 machine_offline` (the send's
offline grace waits on it) and the SDK limit answers `429 sdk_limit_reached`.

## Error Codes

Documented public codes currently emitted by the handlers include:

- `unauthenticated`
- `forbidden`
- `payment_required`
- `github_required`
- `validation_failed`
- `invalid_request`
- `idempotency_key_required`
- `idempotency_key_conflict`
- `machine_not_ready`
- `terminal_session_not_found` (404; only "not yours or doesn't exist")
- `terminal_session_closed` (409; the owner's terminal has ended)
- `machine_edge_unavailable` (409; the machine has no connected edge route; it reconnects on its own)
- `too_many_pending_tickets` (429 with `Retry-After`; the browser holds the most unredeemed terminal tickets it may)
- `terminal_session_name_conflict`
- `terminal_session_reserved`
- `terminal_session_not_closed`
- `invalid_terminal_access_policy`
- `interactive_confirmation_required`
- `terminal_access_policy_changed`
- `provider_unavailable`
- `provider_outcome_unknown`
- `version_conflict`
- `machine_limit_reached`, `tunnel_limit_reached`, `browser_terminal_limit_reached`, `raw_tunnels_limit_reached`, `tunnel_names_limit_reached` (409)
- `internal_error`

Adding, removing, or renaming public error codes requires contract approval.

## Self-hosted HTTP topology

Relay and tunnel pool policies are independent. Direct peer connectivity is
unchanged. Browser edge pools use `managed-only` or `self-hosted-only`, for either
Personal or a Team workspace. The default is `managed-only`. Browser publications
never mix the two kinds or fall back across modes. Personal relay pools choose
between `mixed` (default: global and own), `self-hosted-only` (only own; requires
at least one usable own relay), and `managed-only` (only global).

For relays, every usable own relay is in the pool, including ones added later:
`PUT /v1/selfhost/pools/{capability}` (with `relay`) takes only `mode` (`installation_ids` must be
absent or empty) and `GET /v1/selfhost/pools/{capability}` lists the usable own relays
in `installation_ids`. For tunnels, `PUT /v1/edges/pair` without `primary_region`
or `fallback_region` is automatic (the server keeps the closest two regions of
that kind, nearest first; a new machine measures all regions first before choosing
the first pair); naming `primary_region` (and optional `fallback_region`) chooses
by hand. On own edges, every own tunnel server is in the pool either way, so TCP
and UDP tunnels keep their port reachable after a pair change. `GET` and
`PUT /v1/edges/pair` return `automatic`; `PUT /v1/edges/pair` also returns
`new_addresses` and `need_domain`. `POST /v1/edges/pair/preview` takes the same
body and returns `{new_addresses, need_domain}` without changing anything.
Switching between global and own nodes replaces a taken TCP or UDP port with a
free number instead of refusing. `GET /v1/regions/own` lists regions only when
the workspace picked its own pair by hand (at most two). Changing browser
modes requires stopping active publications first. Team owners and admins manage
the Team pool; members may read it.

Paperboat-managed hostnames cannot be served by a
self-hosted edge. Self-hosted browser publications require a customer domain,
verified DNS pointing at the workspace's one `own-<32 hex>.<tunnel base>` name
(the same target used on Paperboat's edges, so switching requires no DNS change),
and a ready certificate. Infrastructure public HTTPS uses its own trusted
certificate, separately from the pinned carrier identity.

A new self-hosted tunnel may exist before its domain is ready, with an empty
`stable_endpoint` and `summary_code: custom_domain_required`; a TCP-only tunnel keeps an
empty `stable_endpoint` for good, with any other summary. A temporary tunnel similarly
has `endpoint_state: custom_domain_not_ready` and an empty `endpoint`. Domain
instructions expose all required address and ACME delegation records before
readiness waits. Ready resources expose only the verified customer URL. Native
internal activation identities are not public URLs.

Inventory follows the selected browser mode. An unavailable self-hosted pool
returns no eligible managed fallback. Account removal and operator revocation
fence subsequent authorization. TCP and origin TLS pass-through retain their
own protocol-specific eligibility and trust boundaries.

Self-hosted usage reports must be signed by that installation's distinct usage key and
match its assigned account, environment, route and generation. They retain idempotent
traffic counters, but cannot debit Paperboat bandwidth quota: an independent operator's
assertion of bytes is not billing authority. Managed-node accounting and account/machine
entitlements keep their existing behavior. The operator pays its infrastructure costs.
# Personal and team subscriptions

`GET /v1/billing/workspaces/personal` returns your personal subscription.
`GET /v1/billing/workspaces/teams/{team_id}` returns a current team's subscription;
membership is required. Each workspace exposes `/products`, `/topups`, `/checkout`, and
`/portal`. Checkout and portal require browser authentication, CSRF protection and
an `Idempotency-Key`; team mutations additionally require the owner or a billing admin
(`billing.manage`).
Return URLs must use a configured dashboard origin.

Team billing exposes `seats_bought` and `seats_used` (active members including the
owner plus pending, unexpired invitations). Only the owner and billing admins manage billing.
`GET /v1/billing/workspaces/teams/{team_id}/seats/preview?quantity=N` previews a
quantity change; `POST /v1/billing/workspaces/teams/{team_id}/seats` with
`{"quantity":N}`, CSRF and `Idempotency-Key` commits it. Both return
`{amount_due_now,currency,next_invoice_amount,next_invoice_at}` in `data`;
amounts are currency minor units, the date is RFC3339.

Increases use Stripe `always_invoice` and require immediate payment, without
moving the renewal date. Reductions schedule a lower quantity at renewal, with
no immediate credit or refund; `scheduled_seats` and `scheduled_seats_at` show
that intent while `seats_bought` remains the paid current quantity. The requested
quantity must cover used seats (`409 seats_in_use`). Invitations reserve a seat;
full teams get `409 seat_required`. Acceptance uses the reservation. Removing a
member or cancelling/expiring an invite changes usage only. A scheduled reduction
also bounds new reservations. A pending payment operation must be retried with
the same key (`409 billing_pending` / `503 provider_outcome_unknown`); membership
reconciliation never changes purchased quantity. Other role, resource and
personal subscription boundaries remain independent of seats.

Free and Pro provide the same personal features and differ in count limits
(changed in the admin panel, starting at): machines 100 and 1000, concurrent tunnels 10 and 100, console browser
terminals 10 and 100; Teams are advertised as unlimited, with hidden ceilings of 10000, 10000 and
1000. A new resource past its limit is refused and existing ones keep working. Every plan
includes an amount of traffic, and runs slower once it is used up. An uncertain checkout must retain its operation ID; a
successful overview refresh does not prove that a purchase failed. Superseded Polar runtime, routes and configuration have been removed; historical migrations remain.

Machine metadata uses `alias` as its only name and selector. Machine setup accepts
`alias`; `PATCH /v1/machines/{machine_id}` replaces it. Machines have no description.
Machine IDs and existing aliases survive migration. Shared environment descriptors and configuration status expose the same `alias`.
Aliases are unique within a personal owner or owning team. Sharing does not rename
machines; consumers reject ambiguous aliases across visible machines. Existing team
collisions remain diagnosable; new conflicting renames and ownership transfers fail.

Machine services use `GET /v1/machine-services` for the caller-authorized, short-lived
port snapshot (CLI bearer or authenticated dashboard session). Each authorized port
includes `browser_url` as `https://<port>.<alias>.<local access domain>` when its alias is
unambiguous in the caller's account namespace. Listing allocates no public hostname
or activation policy. The URL requires the signed-in native daemon, a ready local
TLS certificate and an exact current private-access grant; it has no hosted fallback.
Ambiguous shared aliases retain service metadata but omit the browser URL.
Each item also carries `port_names` (`<name>.<alias>.<domain>`; a machine name beats an
all-machines name of the same label), `top_level_names` (`<name>.<domain>`; a machine named
`<name>` wins), `front_desk` (`{port, scheme}`, default 80/http: where an unmatched
`<name>.<alias>.<domain>` goes), `lan_services` (the machine's host and subnet services the
caller may reach: `{id, name, kind, target, ports, address?, hosts?}`) and `exit_node` (offered and the
caller may use it). Only names of listed ports and reachable services are delivered: a name never
grants access, and a machine with nothing for the caller is not listed.
Services are names on a machine: one of its ports (`kind` `port`), a LAN host and ports reached
through it (`host`: an IP address or DNS name; it gets a client address 127.100.128.1-127.100.255.254
and a common-port check by the publishing machine, `ports_checking`) or a LAN range (`subnet`: a CIDR,
IPv4 /16-/32, IPv6 /48-/128). `GET /v1/services` pages the selected workspace's services (`machine_id`,
`q`, `limit`, `offset` or `cursor`; `total` and `next_cursor`), `POST /v1/services` publishes (machine
managers; workspace owners and admins for `all_machines` and `top_level` port names; 403 `publish_denied` when a policy rule denies it; 409 `name_taken`
names the service holding a name, 409 `name_is_machine`, 422 `target_refused` for loopback, link-local,
metadata, multicast and broadcast addresses and `.local`/`.lan`/single-label names), `PATCH
/v1/services/{service_id}` renames or adds and removes ports, `DELETE /v1/services/{service_id}`
unpublishes and `POST /v1/services/{service_id}/wake` sends Wake-on-LAN from the publishing machine
(409 `no_mac` without a MAC from discovery). `GET /v1/services/{service_id}/hosts` pages a subnet's hosts
that have an address (`q`, `limit`, `offset`: `{ip, address, ports, name?, ports_checking}`; `host_count` on
the service counts them); a host gets one when a scan finds it or someone first uses it, and `POST` with
`{ip}` gives it one now (422 `not_in_subnet`). Ports are always a known list (`[22, 80, "8000-8100", "53/udp"]`); there is
no "all". `POST /v1/machines/{machine_id}/discover` asks a machine for its LAN neighbours (ARP and mDNS;
managers, one scan per 30 seconds) and `GET /v1/machines/{machine_id}/discovered` reads the result.
`GET`/`PUT /v1/machines/{machine_id}/exit-node` reads and sets the exit node offer (managers). The
machine itself reads `GET /v1/runtime-lan-requests` and reports to `POST /v1/runtime-discoveries`
(runtime identity and machine proof).
`GET`/`PUT /v1/machines/{machine_id}/front-desk` reads and sets the front desk (machine managers).
`GET`/`PUT /v1/machines/{machine_id}/private-access-policy` provides
metadata-manage-authorized personal automatic-access settings (it starts enabled and
applies only to personal ownership). Team members reach the ports of a machine shared into
a team only when the machine's `private_access` grant (member or all-members) applies to them
and the team setting `allow_private_access` is on (default off; it is a line of the team's access policy
file, and saving the file moves the team generation and so ends the sessions already admitted). With the setting off the admission request answers 403 `team_private_access_off`.
A port that a deny rule closes answers 403 `port_blocked_by_owner` or `port_blocked_by_team`, only to who may use private access on the machine otherwise.
Administrative membership alone never grants use. Explicit lazy-port policies
and private TCP routes remain independent allowances, including ports below 1024. Default (automatic) private access covers ports 80, 443 and 1024 and above.

The returned discovery-policy generation is persisted independently of native source
policy generations. It advances when the derived enablement or explicit-port set
changes, including audience changes; unchanged refreshes preserve it.

Signed runtime observations carry `machine_services` (`paperboat.machine-services/v1`),
at most 64 distinct ports with a selected `ipv4` or `ipv6` loopback family, installation,
boot, and announcement generation. The signed `sampled_at` bounds the snapshot lease
to 30 seconds, preventing replay from renewing availability. Responses carry
`machine_service_policy` with discovery generation, automatic-discovery enablement,
and sorted explicit ports. No process names or payloads are announced.

Native `machine_service` grants bind machine ID and `tcp:<port>` to the selected
installation, boot, authorization source, and announcement generations. Grant expiry
is an admission deadline; an admitted stream must renew its exact authority through
signed `POST /v1/runtime-machine-services/authorize` at least every 10 seconds. Each
renewal lasts at most 30 seconds and, for a LAN service, names the published kind and target the
machine checks before it dials, and `denied`, the targets a deny rule closes to this caller by every route; current caller/session/source revocation or a changed
boot/announcement stops renewal. Native bytes remain end-to-end encrypted.
Browser `pPORT-environmentlabel` hostnames use the tunnel domain and
existing lazy activation only after exact authorization. Browser TLS terminates at
the edge. HTTP is the default target scheme; an explicit lazy policy selects another
supported scheme. Machine-service listing includes the stable environment label.
Team IDs used as hostname labels contain lowercase letters, digits and interior
hyphens only, up to 63 characters; opaque account/resource IDs retain their own rules.

## Operation support reference

User-facing failures use one `support_reference` (`support_` plus a canonical lowercase UUIDv4).
Clients carry it in `Support-Reference` on PB control requests and reuse it through retries;
the server returns it in the response header and error envelope. Request IDs and Sentry
event IDs remain internal mappings. The audited staff lookup and account-safe status APIs,
privacy policy, reporting configuration and retention are documented in
[support references](runbooks/support-references.md).

# Resource bandwidth history

`GET /v1/usage?start=<RFC3339>&end=<RFC3339>&workspace=<personal-or-team>`
returns accepted upload/download measurements for the authenticated active workspace.
Optional `actor_account_id`, `resource_id`, `mode` (`direct`, `relay`, `edge`) and `hosting`
(`managed`, `self_hosted`, `none`, `unknown`) filter both totals and details. Windows
span at most 90 days; history retains the past 90 days. Measurement interval ends
fall in the half-open `[start,end)` window. Series use UTC hours through 48 hours
and UTC days thereafter. Detail limits are 200 resources and 32 paths per resource;
`truncated` exposes omissions while totals and series retain all matching bytes.
`resource_route_id` distinguishes machine service ports without inventing resource IDs.
`actor_account_id` selects the retained member responsible for traffic inside that exact workspace;
it filters totals, series and both detail pages together. Native reporting never accepts an actor
from the machine: the server snapshots it from admitted authority. Earlier unattributed team traffic
remains in workspace totals and is omitted from member-filtered results.
`updated_at` is the latest actual workspace report/measurement (year 0001 when absent).

`POST /v1/usage/native` uses the current signed machine identity and exact-body
machine proof. The body contains at most 64 per-stream/path/minute absolute
successful application byte counters, plus optional cumulative `unrecorded_bytes`,
`expired_bytes`, and `recording_incomplete` quality signals. Upload means host read;
download means host write. Retained server issuance determines the exact resource,
workspace, machine generation, and browser attachment node. Replays and lower
counters do not inflate history. Delivery is limited to seven days, counters to
1 TiB per direction per stream/path/minute, and storage admission to 8192 records
per machine/minute. `accepted` and `rejected_indices` acknowledge entries separately.
An empty report array sends a quality heartbeat. Reporting preserves historical
authority after revocation without authorizing new access. Coverage exposes missing,
stale, dropped, or incomplete native reporting; unknown relay nodes remain unknown.

The history projection reuses accepted edge receipt deltas and snapshots resource
and node labels. Canonical public, private, and team tunnel HTTP/WebSocket traffic
uses the admitted tunnel's exact route, generation, workspace, and edge node.
The edge records application traffic once, excluding admission messages and internal
carrier legs, through its existing signed usage receipts and bandwidth allowance checks.
Private tunnels opened through the native PAC proxy refresh their exact signed-grant
accounting authority per HTTP request while retaining the proxy connection lifetime.
Old receipts without a retained workspace binding and native
sessions issued before reporting authority existed are unavailable. These product
observations do not add or duplicate billing debits and contain no file, terminal,
environment, or target payloads. See [OpenAPI](openapi.json) for the response schema.


### Workspace activity

`GET /v1/activity?workspace=personal` returns `{data:{items,next_cursor?}}`.
Cookie sessions or `account:read` bearer access are accepted; team activity
requires a member holding `audit.read` (owner, admin or auditor). Optional `machine_id`, comma-separated
`area`, substring `q` (200 bytes), opaque `cursor` and `limit` (1–200, default 50)
filter the newest-first page. Events include `id`, `occurred_at`, `action`,
`actor:{kind,id}`, `target:{kind,id,name?}` and optional `machine:{id,name}`.
Names and exact workspace ownership are retained at audit insertion, never inferred
from a resource's later owner. Raw metadata is never returned. Earlier events with
no retained scope and unsupported/internal resource kinds are omitted. The feed
covers scoped machine, terminal, tunnel, team, user and machine-environment
audits within the workspace plan's retention (Free 30, Pro 90, Team 365 days). Empty matches
return an empty array. Invalid filters or cursor return 400 `invalid_activity_query`, missing
auth 401, unavailable workspace or insufficient team role 403, and storage failure 500
`activity_unavailable`.

`GET /v1/flows?workspace=personal` returns the network flow log,
`{data:{flows,next_cursor?,retention_days,dropped}}`, newest first by `started_at`. Readers are the activity
log's. Optional `machine_id` (destination), `src_account_id`, `consumer`, `outcome` (`allowed`, `denied`),
`since`, `until` (on `started_at`), opaque `cursor` and `limit` (1–200, default 50). Each flow has `id`,
`started_at`, `last_seen`, `ended_at` (null while open), `duration_ms`, `open`,
`source:{account_id,email,machine_id,machine_name}`, `destination:{machine_id,machine_name,target}`, `protocol`,
`path:{mode,node_id}`, `bytes_up`, `bytes_down`, `outcome`, `reason`, `count` and `access_session_id`. Flows are
kept per plan (Free 0 = off, Pro 30, Team 90 days); a plan with flow retention 0 returns 409 `plan_required`.
`dropped` counts flows the workspace's machines did not log (caps) in the window. `GET /v1/flows/export?format=csv|json`
exports a team workspace's flows (400 `flows_export_team_only` otherwise) and records `flow_log.exported`.
Invalid filters return 400 `invalid_flows_query`.

`totals.by_path` and each series point's `by_path` contain
`{mode, hosting, upload_bytes, download_bytes}` aggregates over all matching
measurements, independently of resource/path pagination, and add up to the
combined totals. Modes are `direct`, `relay` and `edge`: what a relay or an edge
did not carry went directly. Hosting is `managed`,
`self_hosted`, `none`, and `unknown` when the relay or edge is not identified.
Empty breakdowns are `[]`. Current
machine reporting coverage excludes retired installations and former workspaces.

## Team invitations

`POST /v1/teams/{team_id}/invitations` takes `operation_id`,
`expected_generation`, and exactly one of `email` or `account_id`. An email
invitation can precede signup; the address is normalized to lowercase and does
not create an account. The response and invitation inventory include `email`
when addressed by email, with empty `account_id` until the recipient acts.
Only a current active account with that verified email can discover, accept or
decline it. Acceptance and decline bind the invitation to that account, so a
later email change does not transfer its history or replay authority.

Existing accept, decline, cancellation and inventory endpoints are unchanged.
Malformed recipient inputs return `400 invalid_request`; stale generations or
an existing pending invitation return `409 team_changed`. Administrators keep
team-scoped inventory access; unrelated accounts cannot discover invitations.
