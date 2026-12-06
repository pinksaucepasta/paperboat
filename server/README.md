# paperboat-server

The control plane for Paperboat. It owns identity, billing and metering, enrolled-machine
lifecycle, config-repository assignment, authorization, and tunnel policy.

Live terminal, upload, and preview traffic does not pass through this service.
`paperboat-server` decides, authorizes, meters, and orchestrates.

## Development

The server is a Go service backed by PostgreSQL. Application SQL is generated with `sqlc` from `internal/db/queries`,
while Goose owns forward-only Postgres migration execution from `internal/db/migrations`.

The server requires real WorkOS credentials for browser authentication. Configure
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
PAPERBOAT_DATABASE_DSN='postgres://...' go run ./cmd/paperboat-server migrate -config config/local.example.json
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

The repo includes a Compose-based production stack under `deploy/`. It runs one-shot
migration job and the backend server on loopback. PostgreSQL is
external: set `PAPERBOAT_DATABASE_DSN` to its connection string. Start from
`deploy/.env.example`, provide the required values and mounted secret files, then run
`docker compose --env-file deploy/.env -f deploy/docker-compose.yml up -d`.

Billing products are managed in Postgres through the operator billing API, which
verifies each Stripe price before writing it. Deployments do not import a billing
catalog file.

Release container tags use `YYYY.MM.DD.X`. Run `tools/release-version.sh next` (repository root), create
that exact tag without a `v` prefix, and push it.

The server image contains only `paperboat-server`. `PAPERBOAT_RELEASES_ROOT_PATH` is the
host release root and defaults to `/opt/paperboat/releases`. Compose mounts that parent
directory read-only at `/srv/paperboat-releases`; the server reads the active release from
the fixed Compose value `PAPERBOAT_RELEASE_DIRECTORY=/srv/paperboat-releases/current`.
Existing deployments may temporarily keep the legacy variable name
`PAPERBOAT_RELEASES_PATH`, but its value must be changed to the parent
`/opt/paperboat/releases`, not the old `/opt/paperboat/releases/current` child. The
canonical variable is `PAPERBOAT_RELEASES_ROOT_PATH` and it takes precedence.

The release publisher validates the parent mount and atomically exchanges the complete
`current` directory only after staged consumer verification. Because the server resolves
files through `current` for every request, the `/tuf/` metadata switches
atomically without restarting the container. The server serves no install script: first
install comes from GitHub (`cli/tools/install.sh`, `install.ps1`). Do not bind-mount the `current` child directly:
Docker would keep serving its old inode after an exchange. The server never receives TUF
signing keys or signing state. Release URLs use `PAPERBOAT_RELEASE_BASE_URL` (or the public
base URL when omitted).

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
PAPERBOAT_PUBLIC_BASE_URL='https://<public-base-url>' \
PAPERBOAT_GITHUB_BASE_URL='https://api.github.com' \
PAPERBOAT_GITHUB_CLIENT_ID='...' \
PAPERBOAT_GITHUB_CLIENT_SECRET='...' \
go run ./cmd/paperboat-server serve -config config/local.example.json
```

## Configuration

Configuration can come from defaults, a JSON file, environment variables, and secret-file
environment variables. Secret-file variables use the same name with `_FILE`, for example
`PAPERBOAT_ENCRYPTION_KEY_FILE`.

Common environment overrides:

- `PAPERBOAT_ENV`
- `PAPERBOAT_HTTP_ADDRESS`
- `PAPERBOAT_PUBLIC_BASE_URL`
- `PAPERBOAT_ALLOWED_ORIGINS`
- `PAPERBOAT_DATABASE_DRIVER`
- `PAPERBOAT_DATABASE_DSN`
- `PAPERBOAT_DATABASE_DIRECT_DSN` (optional: a connection that bypasses any connection pooler, for advisory locks, LISTEN and migrations; empty uses `PAPERBOAT_DATABASE_DSN`)
- `PAPERBOAT_DATABASE_STARTUP_PARAMS` (default `true`; `false` behind a pooler that rejects startup parameters, after `paperboat-server db-role-defaults` has run as the application role)
- `PAPERBOAT_GITHUB_OAUTH_AUTHORIZE_URL`
- `PAPERBOAT_GITHUB_OAUTH_TOKEN_URL`
- `PAPERBOAT_GITHUB_OAUTH_SCOPES`
- `PAPERBOAT_GITHUB_CONFIG_REPO_NAME`
- `PAPERBOAT_GITHUB_CONFIG_REPO_BRANCH`
- `PAPERBOAT_SESSION_KEYS` or `PAPERBOAT_SESSION_KEYS_FILE`
- `PAPERBOAT_ENCRYPTION_KEY` or `PAPERBOAT_ENCRYPTION_KEY_FILE`
- `PAPERBOAT_WORKOS_API_KEY` or `PAPERBOAT_WORKOS_API_KEY_FILE` (also the AuthKit code-exchange secret)
- `PAPERBOAT_WORKOS_CLIENT_ID` or `PAPERBOAT_WORKOS_CLIENT_ID_FILE`

Browser sessions require both values and the existing server encryption key. The
server encrypts WorkOS refresh credentials in PostgreSQL, refreshes them before
the WorkOS access token expires, and rejects older sessions that have no refresh
credential. A confirmed WorkOS refresh revocation ends the Paperboat session;
temporary provider failures deny protected requests until retry succeeds.
- `PAPERBOAT_STRIPE_API_KEY` or `PAPERBOAT_STRIPE_API_KEY_FILE`
- `PAPERBOAT_STRIPE_WEBHOOK_SECRET` or `PAPERBOAT_STRIPE_WEBHOOK_SECRET_FILE`
- `PAPERBOAT_STRIPE_PERSONAL_PORTAL_CONFIGURATION_ID`
- `PAPERBOAT_STRIPE_TEAM_PORTAL_CONFIGURATION_ID`
- `PAPERBOAT_GITHUB_CLIENT_ID` or `PAPERBOAT_GITHUB_CLIENT_ID_FILE`
- `PAPERBOAT_GITHUB_CLIENT_SECRET` or `PAPERBOAT_GITHUB_CLIENT_SECRET_FILE`
- `PAPERBOAT_RELEASES_ROOT_PATH` (Compose host release root; legacy `PAPERBOAT_RELEASES_PATH` is a parent-path-only fallback)
- `PAPERBOAT_RELEASE_DIRECTORY` (fixed to `/srv/paperboat-releases/current` by Compose; configurable only for non-Compose deployments)
- `PAPERBOAT_RELEASE_BASE_URL`
- `PAPERBOAT_PREVIEW_BASE_DOMAIN`
- `PAPERBOAT_TUNNEL_BASE_DOMAIN`
- `PAPERBOAT_DIAGNOSTICS_OBJECT_ENDPOINT`
- `PAPERBOAT_DIAGNOSTICS_OBJECT_REGION`
- `PAPERBOAT_DIAGNOSTICS_OBJECT_BUCKET`
- `PAPERBOAT_DIAGNOSTICS_FORCE_PATH_STYLE`
- `PAPERBOAT_DIAGNOSTICS_RETENTION`
- `PAPERBOAT_DIAGNOSTICS_ACCESS_KEY` or `PAPERBOAT_DIAGNOSTICS_ACCESS_KEY_FILE`
- `PAPERBOAT_DIAGNOSTICS_SECRET_KEY` or `PAPERBOAT_DIAGNOSTICS_SECRET_KEY_FILE`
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
- `PAPERBOAT_MINT_ACTIVE_KEY_ID`
- `PAPERBOAT_MINT_SIGNING_KEYS` or `PAPERBOAT_MINT_SIGNING_KEYS_FILE` as comma-separated
  `kid:base64url` Ed25519 seeds/private keys. Publish the previous key alongside the active
  key for the configured `PAPERBOAT_MINT_JWKS_MAX_AGE` rotation overlap (default 1 h; the trust document's
  Cache-Control max-age uses this one value).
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

MIT. See [LICENSE](../LICENSE).

### Browser session policy

The `browser_sessions` object in `config/local.example.json` contains startup session
policy; JSON durations use nanoseconds, like the existing duration fields. Environment
overrides accept Go duration strings:

| Environment variable | Default |
| --- | --- |
| `PAPERBOAT_BROWSER_SESSIONS_LOGIN_LIFETIME` | `720h` |
| `PAPERBOAT_BROWSER_SESSIONS_LOGIN_ROTATE_BEFORE` | `168h` |
| `PAPERBOAT_BROWSER_SESSIONS_RESOURCE_ABSOLUTE_LIFETIME` | `720h` |
| `PAPERBOAT_BROWSER_SESSIONS_RESOURCE_IDLE_LIFETIME` | `24h` |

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

Invitations expire after 30 days by default. `PAPERBOAT_INVITATION_LIFETIME_SECONDS`
(config `mail.invitation_lifetime_seconds`) is the single policy used for initial
invitations and resends. Configure Resend with `PAPERBOAT_RESEND_API_KEY` or
`PAPERBOAT_RESEND_API_KEY_FILE`, `PAPERBOAT_MAIL_FROM` (a verified sender),
`PAPERBOAT_MAIL_ENDPOINT` (the HTTPS Resend send-email endpoint), and
`PAPERBOAT_MAIL_CONSOLE_ORIGIN` (the configured console origin). The link is always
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
