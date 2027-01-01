# CLI Authorization Contract

Status: Contract frozen implementation target.

This contract owns Paperboat public-client authorization. All JSON responses use the
standard `{ "data": ... }` success envelope or `{ "error": { "code", "message",
"request_id", "details" } }` error envelope. High-entropy secrets are never accepted in
query parameters; only the short `user_code` may appear in the browser approval URL.

## Client And Scopes

The registered client id is `paperboat`. Its exact allowed Paperboat scopes are:

- `account:read`
- `clients:revoke`
- `machines:read`
- `machines:connect`
- `session:refresh`
- `diagnostics:upload`
- `tunnels:read`
- `tunnels:write`
- `operations:read`
- `operations:write`

The CLI must request that exact set. The server rejects missing, duplicate, or additional
scopes; ordering is not significant. Token responses return a normalized space-delimited
list. Unknown clients return `invalid_client`; a non-exact or malformed scope set returns
`invalid_scope`. Other malformed authorization requests return `validation_failed`.

An `app` device (the Paperboat app) requests exactly `account:read`, `machines:read`,
`machines:connect`, `session:refresh`, `tunnels:read`, `inbox:share` and `diagnostics:upload`
(its own error reports and Report a problem).
`inbox:share` narrows `tunnels:write`: it is requestable only where `tunnels:write` is
allowed, is not part of the configured set above, and is accepted on one route only,
`POST /v1/machines/{machine_id}/inbox/share`, with that route's Inbox authorization.

Native send setup (`POST /v1/sends/prepare`) needs the file-transfer
descriptor's `machines:connect` bearer scope; it introduces no new scope.
Inventory reads in the same flow need `machines:read`.

## Device Authorization

`POST /v1/auth/device/authorize` is unauthenticated. It accepts `client_id`,
`client_label`, `device_type`, `os`, and `scopes`, plus the optional `enroll`, `workspace`
and `enrolled_machine_id` for a device that joins the account as a machine (`enroll` and
`enrolled_machine_id` are mutually exclusive; `workspace` requires `enroll`). `client_label`
is presentation-only, trimmed, and length-limited. `device_type` is one of `desktop`, `server`, `container`, or `app` (the Paperboat app on a phone, tablet or TV; device-code sign-in only).
The response contains `device_code`, `user_code`, `verification_uri`,
`verification_uri_complete`, `expires_in`, and `interval`.

Device-code lifetime and polling interval are dynamic server configuration. The response is
authoritative for the grant. The initial production defaults are 600 seconds and 5 seconds;
changing them does not change the wire contract. `verification_uri_complete` contains only
the user code. Device codes have at least 256 bits of entropy. User codes use an
unambiguous uppercase alphabet and are formatted for reading, but comparisons ignore the
separator and ASCII case.

`POST /v1/auth/device/token` accepts exactly `client_id` and `device_code`. Before approval
it returns HTTP 400 with `authorization_pending`. Polling faster than `interval` returns
HTTP 400 with `slow_down`, includes the next `interval` in `error.details`, and resets the
grant's next allowed poll time. Denial and expiry return HTTP 400 with `access_denied` and
`expired_token`. An unknown, malformed, or client-mismatched device code
returns `invalid_grant`. General rate limiting returns HTTP 429 `rate_limited` with
`Retry-After`; thresholds are dynamic configuration applied independently by network,
device grant, and account.

Approval atomically transitions the grant from `pending` to `approved`; it does not consume
the grant or issue tokens. One token issuance atomically transitions the
grant from `approved` to `consumed` while returning
`access_token`, `refresh_token`, `token_type: "Bearer"`, `expires_in`, `scope`, and
`cli_client_session_id`, `machine_id` for an app machine, plus `enrollment` (`bootstrap_token`, `server_url`, `expires_at`,
`workspace_id`, `admission`) when the grant was created with `enroll`. Access-token lifetime is dynamically configured; the initial production
default is 900 seconds. Poll responses and token responses use `Cache-Control: no-store` and
`Pragma: no-cache`.

Repeating a consumed grant with the same high-entropy device code recovers the original
credential pair until the original grant and access expiry, only while its account,
session, access token and unrotated refresh token remain active. Recovery never creates
another session. Encrypted recovery rows are deleted in bounded batches after expiry.

`POST /v1/auth/device/cancel` accepts exactly `client_id` and `device_code`. It returns
HTTP 204, denies a pending or approved grant, and revokes any session issued from the
grant. Cancellation is idempotent and applies existing network and grant rate limits.
Unknown or client-mismatched codes return `invalid_grant`.

Device codes are stored only as keyed hashes. Access and refresh tokens are stored as
keyed hashes plus a protected encrypted recovery response. User-code
lookup uses a separate keyed hash because the short code has low entropy. Raw values are
returned only at issuance or bound recovery and are excluded from logs, traces, audit metadata, and analytics.

## Browser Approval

The dashboard approval endpoints use the HttpOnly WorkOS-backed cookie session. GET requires
the cookie; POST additionally requires the CSRF header and cookie pair.

- `GET /v1/auth/device/requests/{user_code}`
- `POST /v1/auth/device/requests/{user_code}/approve`
- `POST /v1/auth/device/requests/{user_code}/deny`

Lookup returns client label, device type, OS, requested scopes, issue time, expiry, user
code, state, the issuer, the signed-in account, and the device's `enroll`,
`requested_workspace` and `workspace_id` (plus `admission` and `enrolled_machine` when they
apply). An unknown code returns HTTP 404 `device_request_not_found`. It never returns the
device code or any token. Approve and deny take an optional body `{"workspace_id"}`; approving
an `enroll` grant requires it (`personal` or a team the account may add machines to), otherwise
HTTP 400 `workspace_required` or HTTP 403 `workspace_forbidden`, and a grant without `enroll`
rejects it with `validation_failed`. Approval is bound to the
currently authenticated user. Denial and expiry are terminal; approval is an intermediate
state that only the successful token poll may transition to `consumed`. Retrying the same
approve/deny action returns HTTP 200 with the current state and never issues a token set.
Attempting the opposite action returns HTTP 409 `device_request_not_pending`. Acting on
expired or consumed requests returns HTTP
410 `device_request_expired` or `device_request_consumed`.

## Refresh And Revocation

Refresh tokens are bearer credentials sent only as `Authorization: Bearer <refresh_token>`
to `POST /v1/auth/token/refresh`. The required JSON body is
`{"attempt_id":"<64 lowercase hexadecimal characters>"}`; it contains no token.
The client generates the attempt ID from 32 random bytes and durably retains it and the
original bearer under its profile lock before sending the request. A new attempt rotates
once and returns a new access/refresh pair. Concurrent or interrupted retries of that exact
original bearer and attempt ID recover the original pair, without another rotation or
extended expiry. Reuse of a rotated bearer with a different attempt ID revokes the entire
client-session family.

Recovery requires an active account and client session, an unexpired original bearer,
and an active, unexpired successor refresh token. The encrypted receipt expires no later
than either refresh token; revocation removes it and expired receipts are cleaned in bounded
batches. `expires_in` is the remaining original access lifetime, including zero after that
access token expires. The client commits the recovered successor, clears the pending
attempt, and performs a new normal refresh before using an expired access token. It retains
the pending attempt across transport cancellation and credential-save failures so the next
run can resume safely. Responses carry `Cache-Control: no-store` and `Pragma: no-cache`.

`POST /v1/auth/token/revoke` accepts either the current access or refresh token as a bearer
credential and idempotently revokes its client-session family. Retrying with a known token
from an already-revoked family returns success; an arbitrary or unknown bearer remains an
authentication failure and returns HTTP 401, matching OpenAPI. `GET /v1/auth/cli-client-sessions` and
`DELETE /v1/auth/cli-client-sessions/{cli_client_session_id}` accept either the WorkOS-backed dashboard
cookie session (with CSRF on DELETE) or an access token. Bearer listing requires
`account:read`; bearer deletion requires `clients:revoke`. The target must belong to the
same Paperboat account. Logout is session-scoped: `POST /v1/auth/logout` revokes only the
current WorkOS-backed browser session, while `POST /v1/auth/token/revoke` revokes the
calling CLI client-session family. Browser logout also tears down active downstream access
sessions, but it does not revoke independent CLI installations. Account suspension and
administrative account revocation revoke every CLI client-session family. Refresh replay
and explicit client deletion revoke the affected Paperboat family and mark its linked local
access-session records revoked immediately.

`GET /v1/auth/cli-client-sessions` accepts `limit` (1-200, default 50), `offset` (default 0), and an
optional `state=active|revoked`. Its `data` contains `items` and `pagination`. Every item
contains `cli_client_session_id`, `client_id`, `client_label`, `device_type`, `os`, normalized
`scopes`, `state`, `created_at`, `approved_at`, nullable `last_used_at`, nullable
`revoked_at`, nullable `revocation_reason`, and `current`. Pagination contains `limit`,
`offset`, `total`, and nullable `next_offset`. Secrets are never included.

## Credential Profile

Paperboat clients share only a versioned profile contract: issuer/server identity, account
metadata, client-session id, access expiry, and opaque operating-system credential-store
references. Access and refresh values live in DPAPI-protected files on Windows or Linux Secret Service;
on macOS they live in owner-only `0600` files under a `0700` directory, never the Keychain, because
the Paperboat service that shares the sign-in is a system LaunchDaemon with no login Keychain. A plaintext file fallback (`auth.allow_file_fallback`) is off by default; `pb login` turns it
on when no OS credential store is available and no credentials are saved, and the Account
settings can toggle it. Fallback files must be owner-owned regular files with mode `0600`. Profiles are namespaced by normalized
issuer and updated atomically under an inter-process refresh lock.
