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
| `--database-url-file` | PostgreSQL URL of the external database. pbh does not run, back up or restore the database: the server runs its migrations against it on every start, and a failed migration stops the start before anything serves. |
| `--diagnostics-bucket`, `--diagnostics-endpoint`, `--diagnostics-region` (default `us-east-1`), `--diagnostics-access-key-file`, `--diagnostics-secret-key-file` | The S3-compatible object store support diagnostics go to (all required: the server refuses to start in production without it). The endpoint must be the store's `https://` origin without a path (AWS S3, MinIO, R2); pbh uses path-style addressing. |
| `--tls acme` (default) / `--tls internal` | `acme`: Let's Encrypt. `internal`: the proxy's own CA, for private or LAN installs Let's Encrypt cannot reach for the API and download names (the server's own certificates still need the Cloudflare zone). Install copies the CA to `/var/lib/paperboat-selfhost/server/internal-ca.crt`: trust it on every client, and pass it to edges and relays as `pbh install --control-ca`. |
| `--dns-zone-id`, `--dns-token-file`, `--public-dns-zone-id` | Required: the Cloudflare zone ID and a token file (Zone DNS edit) the server issues its certificates with (DNS-01; production requires managed certificates). `--public-dns-zone-id` is the zone of the preview and tunnel names when it differs (default: the same zone). The server generates its ACME account key, master key and certificate owner ID itself in its state directory. |
| `--mail-from`, `--resend-api-key-file` | Optional email sending. |
| `--stripe-api-key-file`, `--stripe-webhook-secret-file` | Optional billing; never asked for. Both or neither. |
| `--sentry-dsn <url>`, `--remove-sentry-dsn` | Report errors to your own GlitchTip, or any server that speaks the Sentry protocol (every install mode). Without a DSN nothing is reported; a rerun replaces or removes it. |
| `--server-image`, `--proxy-image` | Container images; the defaults are this release's own. |

Edges and relays that enrol with this server must have public IP addresses: a production server refuses to claim a
node on a private address (a container, a LAN host), and no setting changes that. `--tls internal` only changes the
certificates of the API and download names; it does not make a private network claimable.

Running the same command again upgrades in place; `pbh update` fetches the latest signed release (the release feed
is built into pbh) and reruns install with the images that release names. A failed upgrade restores the previous
configuration and release, except once the new server has reported ready: the post-deploy migration has run by then,
so the new release is kept and the error is reported. A first install that never serves leaves nothing behind and
disables the service. Prior art: [NetBird's getting-started](https://github.com/netbirdio/netbird),
[Headscale's config](https://github.com/juanfont/headscale) (one required key) and Pangolin's installer
(base domain and email, its own Traefik).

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
| `pbh update` | Update to the latest signed release (the dashboard's Update button runs the same steps); shows current → latest, asks to confirm, rolls back on failure. |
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
