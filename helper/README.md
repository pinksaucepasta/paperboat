# pbh

`pbh` installs and manages a self-hosted Paperboat relay and/or tunnel edge on one Linux host. The
relay carries your machines' connections when they cannot reach each other directly; the edge serves
your previews and tunnels. Installing a node assigns it to no account: you claim it afterwards in the
dashboard (Network → Add self-hosted node).

Requirements: Ubuntu 22.04/24.04/26.04 or Debian 12/13 on amd64 or arm64, systemd, Docker (the installer adds it
from Docker's official apt repository when missing), and public inbound connectivity.

## Install

```sh
curl -fsSL https://get.pprbt.dev/selfhost | sh                              # asks what to run
curl -fsSL https://get.pprbt.dev/selfhost | sh -s -- --relay                  # or --edge, or --both: no questions
```

It prints a claim address and a single-use code that lasts fifteen minutes. Paste both into the dashboard.
`pbh selfhost code` prints a fresh one. Running the same command again upgrades in place and keeps your data.
Ports, certificates, DNS and flood protection are described in [deploy/README.md](deploy/README.md).

## Install the server

`pbh install --server` installs the control plane (the Paperboat server, a migration step and a Caddy HTTPS proxy)
on its own host, against a PostgreSQL you run. The server, edges and relays are separate hosts: the server host
needs ports 80 and 443 for itself, so it cannot also run `pbh install --relay/--edge/--both`.

```sh
pbh install --server --domain example.com --email ops@example.com \
  --workos-client-id client_... --workos-api-key-file ./workos-key \
  --database-url-file ./database-url \
  --diagnostics-bucket my-diagnostics --diagnostics-endpoint https://s3.example.com --diagnostics-access-key-file ./s3-access --diagnostics-secret-key-file ./s3-secret
```

On a terminal pbh asks for what is missing; without one it names the missing flags. Secrets are only ever files
(`*-file`), never command-line values (`ps` and `sudo` logs show those); pbh copies them owner-only into
`/var/lib/paperboat-selfhost/server/secrets` and passes the server their paths. The API answers on
`api.<domain>`, release downloads on `get.<domain>`; both names must resolve to the host and ports 80 and 443 be
open to the internet (Let's Encrypt connects to them).

| Flag | Meaning |
|---|---|
| `--domain`, `--email` | Base domain, and the address for certificates and the first operator account. A rerun cannot change them. |
| `--workos-client-id`, `--workos-api-key-file` | WorkOS sign-in. |
| `--database-url-file` | PostgreSQL URL of the external database. pbh does not run, back up or restore the database (back it up where it runs, with point-in-time recovery): a failed migration stops the start before anything serves. |
| `--diagnostics-bucket`, `--diagnostics-endpoint`, `--diagnostics-region` (default `us-east-1`), `--diagnostics-access-key-file`, `--diagnostics-secret-key-file` | The S3-compatible object store support diagnostics go to (all required: the server refuses to start in production without it). The endpoint must be the store's `https://` origin without a path (AWS S3, MinIO, R2); pbh uses path-style addressing. |
| `--tls acme` (default) / `--tls internal` | `acme`: Let's Encrypt. `internal`: the proxy's own CA, for private or LAN installs Let's Encrypt cannot reach for the API and download names (the server's own certificates still need the Cloudflare zone). Install copies the CA to `/var/lib/paperboat-selfhost/server/internal-ca.crt`: trust it on every client, and pass it to edges and relays as `pbh install --control-ca`. |
| `--dns-zone-id`, `--dns-token-file`, `--public-dns-zone-id` | Required: the Cloudflare zone ID and a token file (Zone DNS edit) the server issues its certificates with (DNS-01; production requires managed certificates). `--public-dns-zone-id` is the zone of the preview and tunnel names when it differs (default: the same zone). The server generates its ACME account key, master key and certificate owner ID itself in its state directory. |
| `--mail-from`, `--resend-api-key-file` | Optional email sending. |
| `--stripe-api-key-file`, `--stripe-webhook-secret-file` | Optional billing; never asked for. Both or neither. |
| `--sentry-dsn <url>`, `--remove-sentry-dsn` | Report errors to your own Sentry or GlitchTip (every install mode). Without a DSN nothing is reported; a rerun replaces or removes it. |
| `--server-image`, `--proxy-image` | Container images; the defaults are this release's own. |

Edges and relays that enrol with this server must have public IP addresses: a production server refuses to claim a
node on a private address (a container, a LAN host), and no setting changes that. `--tls internal` only changes the
certificates of the API and download names; it does not make a private network claimable.

### Upgrades

One command upgrades a server, ours and yours alike: `pbh update` (the newest signed release, or `--to VERSION`,
which may also go back), `pbh update --server-image REF` for a build that is not a signed release, or `pbh install`
again with new settings. The new server never replaces the serving one in place:

1. **Check, before anything changes.** The new server image checks its whole configuration with the new settings
   (`--env-file`) exactly as it would at start (`paperboat-server schema`); a missing or invalid setting stops here
   with the server's own message. Going back to an older server is refused when the database holds a
   post-deployment migration that server predates, unless a schema-skew check passed for that pair
   (`--schema-skew-ok`).
2. **Restore point.** pbh prints the time (UTC) before its first migration and keeps it in its status: the database
   host's own point-in-time backup restores to it. pbh takes no dump.
3. **Pre-deployment migrations only**, which the serving server runs beside.
4. **The new server starts beside the serving one** (loopback `127.0.0.1:8081` or `:8080`, whichever is free) and must
   answer `/readyz`.
5. **Traffic steps**, each a reload of pbh's Caddy with no restart and no dropped connection. From the first step,
   requests carrying `Paperboat-Route: next` go to the new server while it passes its health checks (else to the
   serving one): a probe device sends it to reach the new version before any user. Everyone else: 5%, 25%, 50% of
   new clients (`--steps`), sticky per client by cookie, then 100%. Each step holds 2 minutes (`--hold`;
   `PAPERBOAT_UPGRADE_HOLD`, `PAPERBOAT_UPGRADE_STEPS`) and moves on only if, at every check (every 5 s), the new
   server ran and answered `/readyz`, the serving one ran, and the new server answered **no** request with a 5xx
   since the step began.
6. **Promote at 100% and green**: the previous server hands over its background workers, drains its open connections
   (up to 10.5 minutes) and stops; only then do the post-deployment migrations run.

Any red check, `pbh update --abort`, or a stop of the service sends every request back to the previous server, stops
the new one and puts the previous files back; only pre-deployment migrations have run, which the previous server
runs beside. `--force` skips the steps (the new server takes every request once it is ready), for when something
outside keeps tripping them. A failure of the post-deployment migrations leaves the new server serving and is
reported: fix forward. Restarting the service (an update of pbh itself) keeps the serving server and its connections.
A first install that never serves leaves nothing behind and disables the service. Prior art: the Compose rollout and
release canary it replaced (deploy/rollout-server.py, removed), Teleport's halt-on-error rollout
(`lib/autoupdate/rollout/strategy_haltonerror.go`), Coolify's pull-before-switch upgrade (`scripts/upgrade.sh`);
[NetBird's getting-started](https://github.com/netbirdio/netbird), [Headscale's config](https://github.com/juanfont/headscale)
(one required key) and Pangolin's installer (base domain and email, its own Traefik).

## Commands

Run `pbh help` for the list and `pbh <command> --help` for flags and examples.

| Command | What it does |
|---|---|
| `pbh install` | Install or upgrade the node and its systemd service (`paperboat-selfhost.service`). |
| `pbh selfhost code` | Print the claim address and a fresh single-use code. |
| `pbh status` | Show the service state. |
| `pbh logs [--follow] [relay\|edge]` | Show the relay and edge container logs, bounded by `--lines` and `--since`. |
| `pbh journal [server\|edge\|relay]` | Size the host journal that keeps the logs (`PAPERBOAT_LOG_MAX_SIZE`, default 32G; `PAPERBOAT_LOG_KEEP_FREE`, default 10G); install runs it too. Named a component, print its Docker logging as JSON. |
| `pbh restart [relay\|edge]` | Restart the service, or only the relay or the edge. |
| `pbh update` | Update to the latest (or `--to`) signed release (the dashboard's Update button runs the same steps); shows current → target, asks to confirm, rolls back on failure. On a server: the upgrade above; `--server-image`, `--abort`. |
| `pbh doctor` | Check that the host can serve public tunnel ports (firewall, connection limits, reachability from the control plane). |
| `pbh uninstall` | Remove the service and containers, keeping identity and configuration unless you confirm deleting them. |
| `pbh serve` | Run the node in the foreground; the systemd unit runs this. |
| `pbh check-host`, `pbh version` | Check that the host is supported; print the version. |

## Layout

| Path | What |
|---|---|
| `cmd/pbh/` | the command |
| `internal/containers/` | the Docker lifecycle of the relay and edge containers |
| `deploy/` | the installer, its packaging and publication scripts, and the full operator guide |

The relay and edge programs themselves live in [`../relay`](../relay) and [`../edge`](../edge); `pbh`
runs their container images and writes their configuration.

## Development

From the repository root, `go test ./helper/...` and `go vet ./helper/...`.

## License

MIT. See [LICENSE](LICENSE).
