# paperboat-server

The control plane for Paperboat. It owns identity, billing and metering, enrolled-machine
lifecycle, config-repository assignment, authorization, and tunnel policy.

Live terminal, upload, and preview traffic does not pass through this service.
`paperboat-server` decides, authorizes, meters, and orchestrates.

## Development

The server is a Go service backed by PostgreSQL. Application SQL is generated with `sqlc` from `internal/db/queries`,
while Goose owns forward-only Postgres migration execution from `internal/db/migrations`.

There are two builds. `./ee/cmd/paperboat-server` is the full server we run and release. `./cmd/paperboat-server` is the
same server without [`ee/`](ee): nothing outside `ee/` may import it, and `tools/check_server_core.py` checks that in CI.
The core has no billing, so everything is included: no plan, seat, speed or traffic limit applies, only the ceilings that
protect the server (`config.WithoutPlans`). The end-to-end test `TestE2ECoreEdition` runs it. It is not usable yet: it has no
sign-in, says so when it starts, and nobody can sign in or create a team until it has accounts of its own.

A server writes into its database which build it is. The core refuses a database the full server has used.

The full server requires real WorkOS credentials for browser authentication. Configure
`PAPERBOAT_WORKOS_CLIENT_ID` and `PAPERBOAT_WORKOS_API_KEY` (or their secret-file
equivalents) before starting it on the designated remote dev server. Fake WorkOS
verification is available only in tests.

Paperboat lowercases email addresses and removes the local part's first `+` suffix
for every domain. Dots and domain names are preserved. Verified provider identities
for these aliases sign into one account; invitations and contact addresses use the
same canonical email. Refresh and logout remain bound to each provider session. A new
sign-up with an alias of an existing account's address is refused by the WorkOS
registration action (`POST /v1/webhooks/workos/registration`), which names the address to
sign in with.

Apply Postgres migrations:

```sh
PAPERBOAT_DATABASE_DSN='postgres://...' go run ./ee/cmd/paperboat-server migrate -config config/local.example.json
```

Useful checks:

Install Go and `ripgrep`; the Makefile selects the pinned Go toolchain and `sqlc`
generator. Run these commands from `server/`.

```sh
curl -i http://127.0.0.1:8080/healthz
curl -i http://127.0.0.1:8080/readyz
go test ./...
go vet ./...
gofmt -w .
make check
```

PostgreSQL integration tests require a separate, disposable PostgreSQL 17 database.
Without `PAPERBOAT_TEST_DATABASE_DSN`, those tests are skipped by `make check`.
Create a database named `lane_test` on a server where the role may create databases, then run, for example:

```sh
PAPERBOAT_TEST_DATABASE_DSN='postgres://localhost:5432/lane_test?sslmode=disable' make check
```

`make test` and `make race` run every package through `tools/pg-test-exec.sh`, which gives each package its own
empty `lane_<package>_test` database on that server; the suites truncate their whole schema, so never run several
packages against one database yourself (`go test -exec "$PWD/../tools/pg-test-exec.sh" ...` for a direct `go test`).

Use your local test credentials if authentication is required. Never point this variable
at an application database; integration tests can change or remove test data.

## Deployment

The server runs under pbh, for Paperboat's own deployment and for self-hosters alike: `pbh install --server` installs
it with its Caddy proxy against an external PostgreSQL, and `pbh update` (or `deploy/release.py`) upgrades it beside
the serving one (helper/README.md, deploy/README.md). Its settings are one file, `pbh install --server --env-file`,
with the names the server reads (`deploy/.env.example` documents them; `shared/serverenv` lists what pbh accepts).

Billing products are managed in Postgres through the operator billing API, which
verifies each Stripe price before writing it. Deployments do not import a billing
catalog file.

Release container tags use `YYYY.MM.DD.X`. Run `tools/release-version.sh next` (repository root), create
that exact tag without a `v` prefix, and push it.

The server image contains only `paperboat-server`. pbh mounts the host release root `/opt/paperboat/releases`
read-only at `/srv/paperboat-releases` and, once `current/tuf` exists there (a published origin), points
`PAPERBOAT_RELEASE_DIRECTORY` at its `current` child.

The release publisher validates the parent mount and atomically exchanges the complete
`current` directory only after staged consumer verification. Because the server resolves
files through `current` for every request, the `/tuf/` metadata switches
atomically without restarting the container. The server serves no install script: first
install comes from GitHub (`cli/tools/install.sh`, `install.ps1`). Do not bind-mount the `current` child directly:
Docker would keep serving its old inode after an exchange. The server never receives TUF
signing keys or signing state. Installer and update URLs use `PAPERBOAT_RELEASE_BASE_URL`; an official image
defaults to the official release feed (`config.DefaultReleaseBaseURL`, set at image build from the repository
variable `PAPERBOAT_RELEASE_BASE_URL`), a source build to the public URL.

The server exposes health/readiness, authentication, machine billing, machine, environment,
and config-repository APIs. See [docs/api.md](docs/api.md) and
[docs/contracts/http-api.md](docs/contracts/http-api.md) for the maintained interface.
P2P control-stream, endpoint-identity, regional-selection, and global-disable recovery is
defined in [docs/runbooks/p2p-control-plane.md](docs/runbooks/p2p-control-plane.md).

For direct server OAuth testing, set the GitHub OAuth app callback URL to:

```text
https://<public-base-url>/v1/github/oauth/callback
```

Run the server with:

```sh
PAPERBOAT_DOMAIN='<domain>' \
PAPERBOAT_GITHUB_CLIENT_ID='...' \
PAPERBOAT_GITHUB_CLIENT_SECRET='...' \
go run ./ee/cmd/paperboat-server serve -config config/local.example.json
```

## Configuration

Configuration can come from defaults, a JSON file, environment variables, and secret-file
environment variables. Secret-file variables use the same name with `_FILE`, for example
`PAPERBOAT_ENCRYPTION_KEY_FILE`.
That key also encrypts what people may type secrets into: recipe files and tunnel header, path and redirect rules.
`paperboat-server migrate` needs it, because it encrypts rows written before that.

Tuning values (limits, lifetimes, timeouts, retries, provider endpoints) live in `Default()`
in `internal/config/config.go`, the one place they change; the environment carries only the
inputs below. `PAPERBOAT_DOMAIN` is the preview and tunnel domain and every other public name
derives from it (`internal/config/domain.go`, after Pangolin's one base domain): `api.<domain>`
(public URL), then under the API host's parent (the infrastructure domain) `app.` (console),
`runtime.` (machine runtime hosts and edge carrier tunnels: a wildcard certificate and DNS records
of their own), `local.` (local-access names `<port>.<alias>.local.<infra>`, resolved only by pb's
split DNS on clients, like Tailscale's ts.net, Headscale's `dns.base_domain` and NetBird's DNS
domain) and `challenges.` (ACME DNS-01 zone). Those labels are reserved tunnel names, and the
console sits at `app.` beside the API. The apex is your own site: it is not an allowed origin or the mail
site unless you set `PAPERBOAT_MAIL_SITE_URL`. Previews and tunnels share `preview.<domain>` (production refuses
a different tunnel domain). With one domain the server publishes its global node names under the domain
itself. A field
set in a config file keeps its value. Add your preview domain to the
[Public Suffix List](https://publicsuffix.org/submit/): customer previews are subdomains of it, and
without a listing browsers treat them and the console as one site (shared cookies, no site isolation).
Derivation never strips a label into a public suffix (`example.co.uk` and `x.vercel.app` have no parent
of their own).

Required in production:

- `PAPERBOAT_ENV=production`
- `PAPERBOAT_DOMAIN`
- `PAPERBOAT_DATABASE_DSN`
- `PAPERBOAT_WORKOS_CLIENT_ID` and `PAPERBOAT_WORKOS_API_KEY` (or `_FILE`; the API key is also the AuthKit code-exchange secret)
- `PAPERBOAT_STATE_DIRECTORY`: the keys the server makes itself (`session_keys`, `encryption_key`,
  `mint_signing_keys`, `edge_control_credential`) are created there once, mode 0600, and reused on
  every start. A key given as `PAPERBOAT_SESSION_KEYS`, `PAPERBOAT_ENCRYPTION_KEY`,
  `PAPERBOAT_MINT_SIGNING_KEYS` or `PAPERBOAT_EDGE_CONTROL_CREDENTIAL` (or `_FILE`) wins. Rotation:
  the new key first in a ring file (`new,old`), or another `kid:key` in `mint_signing_keys` plus
  `PAPERBOAT_MINT_ACTIVE_KEY_ID` (default `current`). Every instance sharing a database must share
  the directory or be given the keys; back it up with the secret files.
- The managed-certificate settings and diagnostics object storage below.

Overrides, only where a deployment differs from the derived names:

- `PAPERBOAT_PUBLIC_BASE_URL`: the API on another domain (production keeps it apart from the preview domain)
- `PAPERBOAT_BROWSER_LOGIN_ORIGIN`: console origins, comma-separated, primary first
- `PAPERBOAT_ALLOWED_ORIGINS`, `PAPERBOAT_RUNTIME_BASE_DOMAIN`, `PAPERBOAT_LOCAL_ACCESS_BASE_DOMAIN`, `PAPERBOAT_SSH_ENDINGS`, `PAPERBOAT_MAIL_FROM`
- `PAPERBOAT_RELEASE_BASE_URL` (default: the official release feed) and `PAPERBOAT_RELEASE_DIRECTORY` (only a server
  that publishes its own releases)
- `PAPERBOAT_HTTP_ADDRESS` (default `127.0.0.1:8080`), `PAPERBOAT_TRUSTED_PROXY_CIDRS`
- `PAPERBOAT_MCP_AUTHORIZATION_SERVER`: turns on the hosted MCP endpoint `/v1/mcp` for cloud agents (see
  "Hosted MCP" below); unset or empty, the endpoint and its metadata are off and the server starts as before.
- `PAPERBOAT_DATABASE_DIRECT_DSN` (a connection that bypasses any connection pooler, for advisory locks, LISTEN and migrations; empty uses `PAPERBOAT_DATABASE_DSN`), `PAPERBOAT_DATABASE_REPLICA_DSN`
- `PAPERBOAT_DATABASE_STARTUP_PARAMS` (default `true`; `false` behind a pooler that rejects startup parameters, after `paperboat-server db-role-defaults` has run as the application role)
- `PAPERBOAT_CONFIG_SYNC_MODE`, `PAPERBOAT_MINT_WITHDRAWN_KEY_IDS`
- `PAPERBOAT_LOG_LEVEL` (default `info`): `debug` also logs every answered request; by default only failed requests and
  those over 1 s are logged

Optional features (each group all or nothing): GitHub OAuth for config sync
(`PAPERBOAT_GITHUB_CLIENT_ID`, `PAPERBOAT_GITHUB_CLIENT_SECRET`), Stripe (`PAPERBOAT_STRIPE_API_KEY`,
`PAPERBOAT_STRIPE_WEBHOOK_SECRET`, `PAPERBOAT_STRIPE_PERSONAL_PORTAL_CONFIGURATION_ID`,
`PAPERBOAT_STRIPE_TEAM_PORTAL_CONFIGURATION_ID`, `PAPERBOAT_BILLING_STRIPE_TAX`), Resend mail
(`PAPERBOAT_RESEND_API_KEY`, `PAPERBOAT_MAIL_RECORD_ONLY`, `PAPERBOAT_MAIL_ABUSE_MAILBOX`), Team
Inbox receipts (below), the GitHub App (`PAPERBOAT_GITHUB_APP_ID`, `PAPERBOAT_GITHUB_APP_SLUG`),
GlitchTip error reporting (`PAPERBOAT_SENTRY_*`), PostHog (`PAPERBOAT_POSTHOG_*`), operator tokens
(`PAPERBOAT_STATUS_NODES_TOKEN`,
`PAPERBOAT_CONSOLE_CLIENT_IP_KEY`), `PAPERBOAT_OPERATOR_EMAIL`, regional server nodes
(`PAPERBOAT_REGIONAL_*`), release authority keys (`PAPERBOAT_RELEASE_AUTHORITY_*`) and test
fixtures (`PAPERBOAT_TEST_FIXTURES_TOKEN`: names under `smoke.<domain>` in the certificate zone).

Diagnostics object storage (required in production):

- `PAPERBOAT_DIAGNOSTICS_OBJECT_ENDPOINT`, `PAPERBOAT_DIAGNOSTICS_OBJECT_REGION`, `PAPERBOAT_DIAGNOSTICS_OBJECT_BUCKET`
- `PAPERBOAT_DIAGNOSTICS_ACCESS_KEY` and `PAPERBOAT_DIAGNOSTICS_SECRET_KEY` (or `_FILE`)
- `PAPERBOAT_DIAGNOSTICS_FORCE_PATH_STYLE`

Managed certificates (`PAPERBOAT_CERTIFICATES_*`, required in production): see
`deploy/.env.example` and [the certificate runbook](docs/runbooks/preview-tunnel-control-plane.md).

Browser sessions require both values and the existing server encryption key. The
server encrypts WorkOS refresh credentials in PostgreSQL, refreshes them before
the WorkOS access token expires, and rejects older sessions that have no refresh
credential. A confirmed WorkOS refresh revocation ends the Paperboat session;
temporary provider failures deny protected requests until retry succeeds.

Team Inbox receipts:

- `PAPERBOAT_RECEIPT_EMAIL_ENDPOINT` — HTTPS endpoint for the existing email delivery service
- `PAPERBOAT_RECEIPT_EMAIL_FROM` — fixed sender address for successful Team Inbox receipts
- `PAPERBOAT_RECEIPT_EMAIL_TOKEN` or `PAPERBOAT_RECEIPT_EMAIL_TOKEN_FILE`

Paperboat delivery is the default. A team owner or admin can instead configure that
team's SMTP host, encrypted connection (STARTTLS on 587 or implicit TLS on 465), username,
password, and From address through the Team Inbox dashboard/API. SMTP passwords are
encrypted with `PAPERBOAT_ENCRYPTION_KEY`, never returned by reads, and removing the team
configuration immediately restores Paperboat delivery. Only public DNS SMTP endpoints are
accepted at delivery time; private, loopback, link-local, and plaintext endpoints are denied.

Receipt delivery posts only `from`, `to`, a fixed subject, and a file count; it never
sends file names, paths, hashes, contents, machine labels, credentials, or download
authority. The request ID is sent as `Idempotency-Key`, and the delivery service must
return `{"message_id":"..."}`. Failed notification delivery is retried at most five
times and does not roll back or duplicate the completed file transfer.
Mint signing keys (`PAPERBOAT_MINT_SIGNING_KEYS`, or the generated `mint_signing_keys`) are
comma-separated `kid:base64url` Ed25519 seeds/private keys; `PAPERBOAT_MINT_ACTIVE_KEY_ID` names the
active one. Publish the previous key alongside the active key for the one-hour trust-document max-age
(`cli_auth.mint_jwks_max_age`).
- `PAPERBOAT_MINT_WITHDRAWN_KEY_IDS` (comma-separated kids): keys that stop verifying at once and are listed in the
  trust document's `withdrawn_key_ids`. Edges drop them when they next fetch the trust document (up to one max-age).
  To withdraw a key without a restart, run `paperboat-server admin mint-key withdraw --key-id <kid> --actor-user-id <id>
  --reason <why>`: every running server refuses the key within a second (LISTEN on `paperboat_mint_withdrawn`) and
  publishes it; servers started later apply the stored set before serving. The active key cannot be withdrawn.


Postgres tables live in the dedicated `paperboat` schema. The migration policy is
forward-only for production releases. Pre-release databases start from
`001_baseline.sql`, followed by the later forward-only migrations. The runner refuses an
older, nonempty schema that predates the baseline; create a fresh database before using
this migration set.

## License

AGPL-3.0, see [LICENSE](LICENSE), except [`ee/`](ee): using that folder in production needs a paid Paperboat
subscription, see [ee/LICENSE](ee/LICENSE).

### Browser session policy

The `browser_sessions` defaults (`DefaultBrowserSessions`): login lifetime 720h, rotation
168h before expiry, resource absolute lifetime 720h, resource idle lifetime 24h. A config file
can change them (JSON durations in nanoseconds).

Durations must be positive whole seconds. Rotation must precede login expiry; resource
idle expiry cannot exceed its absolute lifetime. Restart to apply policy to subsequent
issuance/renewal. Existing stored absolute deadlines remain intact; revoke sessions
explicitly when immediate invalidation is required. Resource access remains capped by
the actual parent login session and current resource authority.

Team activity retains its fixed 90-day audit-integrity contract. Billing usage feedback
and seat-worker cadence remain internal policies rather than exposed tuning knobs.

## Support references

Each operation has one user-facing PB support reference. The server provides audited
staff lookup and account-safe status APIs, with Sentry reporting disabled by default.
See [configuration, privacy, retention and rollout](docs/runbooks/support-references.md).

### STUN

STUN is served only by the registered Paperboat relays; there is no separate STUN server list to configure.

Billing portal configurations must be separate for Personal and Team workspaces.
Each configuration permits price changes only between the monthly and yearly
prices of its own product, uses immediate proration, and disables quantity changes.
Enable payment-method updates, invoice history and cancellation at period end.
Missing configuration makes new portal requests unavailable. Retried operations
retain their original configuration; changing deployment settings does not alter
an existing provider operation.

### Transactional mail and invitations

Invitations expire after 30 days (`mail.invitation_lifetime_seconds`), the single policy
used for initial invitations and resends. Configure Resend with `PAPERBOAT_RESEND_API_KEY` or
`PAPERBOAT_RESEND_API_KEY_FILE`; the sender defaults to `Paperboat <noreply@mail.<site>>`
(`PAPERBOAT_MAIL_FROM` overrides it with another verified sender) and the console origin is the
primary browser login origin. The link is always
that origin plus `/team`; signing in must preserve that destination. Endpoint and navigation URLs have no credentials,
queries or fragments. The deployment mounts key files from its existing secrets
volume; never put the key in source or a command line.

`PAPERBOAT_MAIL_RECORD_ONLY=true` (config `mail.record_only`, default off) is for
test deployments; never set it where people expect mail, and give every instance
sharing a database the same value, or some mail is sent and some only recorded.
Producers queue mail as
usual, with or without a provider key, so the sender and console origin stay
required (the endpoint does not). The worker calls no provider: it ends each due
row in state `recorded`, sets `accepted_at`, and keeps the whole `payload`
(recipient, subject, HTML, text) in `paperboat.transactional_mail_outbox` for test
runs to read. It wins over a configured key and also takes mail that was already
queued, which is then never sent, even after the flag is turned off. `recorded` is
terminal: it is never retried or listed as failed, invitation `delivery_state`
reads `sent`, and retention deletes the row on the same schedule as a sent one
(payload included; sent rows only lose their payload earlier). The operator
overview counts it as its own state. The server logs a warning at startup.

`POST /v1/teams/{team_id}/invitations/{invitation_id}/resend` accepts
`{"operation_id":"<unique operation>"}`. Retry uncertain HTTP outcomes with the
same operation ID. It refreshes the existing invitation, never adds a reservation
for a still-pending invitation, and requires an available seat to revive an expired
one. Accepted and cancelled invitations return 409. Current admins may resend
member invitations; only current owners may resend admin invitations, including
operation replays. A 60-second per-invitation cooldown returns 429 with
`Retry-After` in seconds. Wrong team/invitation returns 404; unauthorized roles 403.

`GET /v1/team-invitations` defaults to `direction=received`; `direction=sent`
returns the caller's own created invitations with current administrative access.
The team-scoped inventory preserves recipient and current owner/admin visibility.
Summaries add nullable `last_sent_at` and `delivery_state`: `unconfigured` means no
message queued (sender not configured or no verified recipient contact), `queued`
includes retries, `sent` means provider acceptance, and `failed` means rejected,
abandoned or suppressed. Provider acceptance does **not** prove delivery.
`last_sent_at` remains the latest actual acceptance across resends, or null.

Mail is enqueued atomically with product state. The worker sends outside database
transactions with immutable payloads and stable Resend idempotency keys, leases,
15-second HTTP timeouts, a 64 KiB response cap, eight attempts with exponential
backoff, and a 23-hour retry horizon (Resend keys last 24 hours). A timed-out send
may already have been accepted; the automatic retry preserves its key. Once the
retry horizon is exhausted, operator investigation is required before explicitly
requesting another send. Cancelled, accepted, expired, deleted/suspended teams and
superseded invitation messages are suppressed. No email bodies, addresses, keys,
or provider response bodies are logged. The generic outbox can serve other product
mail; billing remains the authority for billing state.

Provider contracts: [Send Email](https://resend.com/docs/api-reference/emails/send-email),
[Idempotency Keys](https://resend.com/docs/dashboard/emails/idempotency-keys),
[Errors](https://resend.com/docs/api-reference/errors).

## Hosted MCP

MCP clients that sign in with OAuth (claude.ai, ChatGPT, Claude Code, Codex, Cursor, VS Code and the others listed in
`console/lib/mcp-agents.ts`) connect to `<PAPERBOAT_PUBLIC_BASE_URL>/v1/mcp`. WorkOS AuthKit
is the OAuth authorization server; this server only checks the access tokens AuthKit issues for that URL. The tools are
the shared catalog (`shared/mcpcatalog`), the same names and inputs `pb mcp` serves. Commands, terminals, files, local
apps and ENV stay in `pb mcp` on the person's computer, and so does what a terminal shows: hosted, `session_list` answers
name, machine, state and last activity only, because the rest never reaches Paperboat's servers. The address takes options: `?readonly=1`, `toolsets=a,b`,
`tools=a,b`, and `tool_search=1` (three tools that find and run the others, for a small context). In the WorkOS
dashboard (production environment):

1. Domains: note the AuthKit domain (`<phrase>.authkit.app`, or the verified custom AuthKit domain).
2. Connect → Configuration: turn on **Client ID Metadata Document** (off by default; current MCP clients use it), and
   **Dynamic Client Registration** for older clients.
3. Connect → Configuration → Resource Indicators: add `<PAPERBOAT_PUBLIC_BASE_URL>/v1/mcp` exactly (no trailing slash)
   and set it as the default. Without it AuthKit issues tokens for the environment client ID, which this server refuses.
4. No custom scopes are needed (leave Connect → Configuration → MCP default scopes empty): access follows the
   account's own Paperboat permissions, checked on every request.
5. Sessions (default AuthKit application): keep the access token duration short (default 5 minutes); refresh tokens
   never expire at WorkOS, so this server ends each authorization after `mcp.max_authorization_age` (30 days) and
   revokes it through the WorkOS API.

Then set `PAPERBOAT_MCP_AUTHORIZATION_SERVER=https://<authkit domain>` (the WorkOS API key and client ID must already be
set) and restart. Check: `GET <PAPERBOAT_PUBLIC_BASE_URL>/.well-known/oauth-protected-resource/v1/mcp` names the AuthKit
domain, and `POST /v1/mcp` without a token answers 401 with a `WWW-Authenticate: Bearer resource_metadata=…` header.

### Agents without a browser

An agent in CI or on a server sends an API token (console: Access → API tokens) instead of signing in:

```
Authorization: Bearer pbat_…
```

The token is what it is on the API. Each request a tool makes goes through the API's own token check again
(`mcpTokenRoutes`), so its workspace, scope, expiry and revocation decide, per request, and never more is allowed than
with the same token on `/v1`. Routes that take only a browser session stay closed. The toolset switches below belong to a
sign-in and do not apply. A call that needs the person's approval is refused (`approval_needs_sign_in`), because a token
has nobody to ask. That refusal holds on `/v1/mcp` only: whoever holds the token can call `/v1` directly, where nothing asks
for approval, so give it only the machines and permissions the agent needs. Activity names the token, and revoking it ends the agent's access with the next request.

### What an agent may do

- **Machines, previews, tunnels, services, teams and policies** can be read once connected, exactly as far as the person
  sees them. Everything else, including reading activity and recipes, is **off when an agent connects**: a tool that names
  a scope needs its toolset (`hostedToolsets`) turned on by the person for that ONE authorization in the console
  (`PATCH /v1/mcp-clients/{id}`). That route and `GET`/approve/deny of an approval take the person's browser session with
  CSRF only: an MCP token, CLI login or API token is refused, so an agent can never grant itself anything or approve its
  own call. The grant is read on every call. Only the tool's own scope is added to the replayed requests, for that call.
- **Calls that let more people in or lose something for good** (the tool's `Ask` in the catalog) also need the person's
  approval of the exact call: the first call creates a pending `mcp_approvals` row and returns
  `<console>/settings/agents/approvals/<id>`; once approved there, the same tool with the same arguments (canonical JSON
  hash) runs once. Approvals are bound to the authorization, expire after `mcp.approval_ttl` (10 minutes: long enough to
  notice the agent's request, too short to leave a standing permission), a denial refuses the call until it expires, and
  an account has at most `mcp.max_pending_approvals` waiting.
- **Disconnect** (`DELETE /v1/mcp-clients/{id}`, console or CLI login) ends the authorization at once and revokes at
  WorkOS. WorkOS revokes per user and client, so the person's other authorizations of the same client end with it.
- `mcp.max_in_flight_calls` bounds one account's concurrent hosted calls per server (a tool error, audited).
- **Audit**: every tool call, hosted and local (`POST /v1/mcp-tool-calls`, reported by `pb mcp`), is `mcp.tool.called` in
  the person's own activity under the `agents` area, with tool, outcome, duration and client name, never arguments or
  output; so are connect, expiry, disconnect, toolset changes and each approval step (`mcp.*`).
