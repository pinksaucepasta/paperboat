# pbh

`pbh` installs and manages a self-hosted Paperboat relay and/or tunnel edge on one Linux host. The
relay carries your machines' connections when they cannot reach each other directly; the edge serves
your tunnels. Add a node in the console (Network, your region, Add node): it gives you one command to run on the machine,
which installs pbh and adds the node to that region. Then you choose there what it runs.

Requirements: Ubuntu 22.04/24.04/26.04 or Debian 12/13 on amd64 or arm64, systemd, Docker (the installer adds it
from Docker's official apt repository when missing), and public inbound connectivity.

## Install

```sh
curl -fsSL https://get.pprbt.dev/selfhost | PAPERBOAT_JOIN=<token> sh -s -- --api <server>  # copy the whole command from the console
curl -fsSL https://get.pprbt.dev/selfhost | sh                                      # a new machine: asks what to set up
pbh update                                                                    # the newest version later, keeps your data
```

The token is for one node and lasts one hour. The console shows which ports the node's firewall must let in, and checks
them from outside once it is added.
Ports, certificates, DNS and flood protection are described in [deploy/README.md](deploy/README.md).

## Install the server

`pbh apply` makes a machine what its settings file says: the control plane (the Paperboat server, a migration step and
a Caddy HTTPS proxy), against the PostgreSQL the file names.

```sh
pbh apply --check   # says whether the settings are good, changes nothing
pbh apply
```

All settings are one file, `/etc/paperboat/paperboat.env`, owner root, mode 0600 (prior art: Headscale's one config file whose secrets are a value or a file path,
`docs/ref/configuration-options.md`; NetBird's `setup.env`; the format is Docker's `--env-file` and systemd's
`EnvironmentFile=`): `KEY=VALUE` lines with `#` comments, the names the server itself reads
([server/deploy/.env.example](../server/deploy/.env.example)). For example:

```sh
PAPERBOAT_PARTS=server
PAPERBOAT_DOMAIN=example.com
PAPERBOAT_OPERATOR_EMAIL=ops@example.com
PAPERBOAT_DATABASE_DSN_FILE=/root/secrets/database-url
PAPERBOAT_WORKOS_CLIENT_ID=client_...
PAPERBOAT_WORKOS_API_KEY_FILE=/root/secrets/workos-key
PAPERBOAT_CERTIFICATES_DNS_PROVIDER=cloudflare
PAPERBOAT_CERTIFICATES_DNS_SETTINGS_FILE=/root/secrets/dns.json   # {"api_token":"..."}
PAPERBOAT_DIAGNOSTICS_OBJECT_ENDPOINT=https://s3.example.com
PAPERBOAT_DIAGNOSTICS_OBJECT_REGION=us-east-1
PAPERBOAT_DIAGNOSTICS_OBJECT_BUCKET=my-diagnostics
PAPERBOAT_DIAGNOSTICS_FORCE_PATH_STYLE=true
PAPERBOAT_DIAGNOSTICS_ACCESS_KEY_FILE=/root/secrets/s3-access
PAPERBOAT_DIAGNOSTICS_SECRET_KEY_FILE=/root/secrets/s3-secret
```

- **The console, the admin panel or the watcher on a machine of its own:** in the admin panel, Main servers, Add machine,
  choose it and run the command it shows on the machine. The console and the admin panel need ports 80 and 443 open there;
  nothing else of the server runs on it. A node is added under Regions; a database of its own is set up before the server
  (`docs/self-hosting.md`).
- **Moving the console or the admin panel:** 1. Run that command on the new machine; the old one keeps the name until the page
  answers on the new one. 2. Take the part out of `PAPERBOAT_PARTS` on the server's machine and run `pbh apply`.
  Back: put the part in again there and run `pbh apply`, then remove the other machine under Main servers.
  Without a DNS provider in the settings you point the name at the new machine yourself, before step 1.
- **Secrets** (the server reads each as `NAME` or `NAME_FILE`): give the value inline or a file path. Either way pbh
  copies the value owner-only into `/var/lib/paperboat-selfhost/server/secrets` and passes the server only its path,
  so no secret is in the container's environment or on a command line.
- **What pbh sets itself** is refused in the file: `PAPERBOAT_ENV`, `PAPERBOAT_HTTP_ADDRESS`,
  `PAPERBOAT_STATE_DIRECTORY`, `PAPERBOAT_RELEASE_DIRECTORY`,
  `PAPERBOAT_TRUSTED_PROXY_CIDRS` and `PAPERBOAT_SENTRY_ENABLED` (on only when the file gives `PAPERBOAT_SENTRY_DSN`,
  your own Sentry or GlitchTip). A name neither pbh nor
  the server image reads is refused too, so a typo stops there; pbh asks the image (`paperboat-server settings`).
- **Another server image:** `PAPERBOAT_SERVER_IMAGE` names it without a version; it must be one this release lists, and
  the version always comes from that signed list. `PAPERBOAT_REGISTRY_USER` and `PAPERBOAT_REGISTRY_TOKEN` (or `_FILE`)
  sign in to a private registry for the download only; the login never joins the machine's Docker login.
- **`PAPERBOAT_RELEASE_CHANNEL=next`** makes `pbh update` find releases before they are stable.
- **Checked before anything changes:** the new server image checks the whole file with the database
  (`paperboat-server schema`); a missing or invalid setting stops there with the server's own message.
- `PAPERBOAT_DOMAIN` is kept for good: the API answers on `api.<domain>`, and
  Caddy takes its certificate with that email. With a DNS company (`PAPERBOAT_DNS_PROVIDER`) the server makes the records and
  the certificate over DNS, and no port has to be open for that. Without one the name must resolve to the
  host and ports 80 and 443 be open to the internet (Let's Encrypt connects to them).
- To change a setting, edit the file and run `pbh apply`. Secrets the file no longer names are deleted before the new
  server starts (a failed upgrade puts them back). pbh itself keeps your comments when it writes a setting.
- **The first operator** (`PAPERBOAT_OPERATOR_EMAIL`) signs in to the admin panel with a setup token only this host can
  print: `docker exec "$(docker ps -qf name=server- | head -1)" paperboat-server admin operator-setup-token`.
- The database is external: pbh does not run, back up or restore it (back it up where it runs, with point-in-time
  recovery); a failed migration stops the start before anything serves.

Flags are pbh's own behaviour only:

| Flag | Meaning |
|---|---|
| `--check` | Check the settings and say what would change. |
| `--tls acme` (default) / `--tls internal` | `acme`: Let's Encrypt. `internal`: the proxy's own CA, for private or LAN installs Let's Encrypt cannot reach for the API and download names (the server's own certificates still need the Cloudflare zone). Install copies the CA to `/var/lib/paperboat-selfhost/server/internal-ca.crt`: trust it on every client, and pass it to edges and relays as `pbh install --control-ca`. |
| `--server-image`, `--proxy-image` | Container images by their content (`NAME@sha256:…`, or a local image's ID); the defaults are this release's own. |
| `--hold`, `--steps`, `--force`, `--schema-skew-ok` | How an upgrade rolls out (below). |

Edges and relays that enrol with this server must have public IP addresses: a production server refuses to claim a
node on a private address (a container, a LAN host), and no setting changes that. `--tls internal` only changes the
certificates of the API and download names; it does not make a private network claimable.

### Upgrades

One command upgrades a server, ours and yours alike: `pbh update` (the newest signed release, or `--to VERSION`,
which may also go back), `pbh apply --server-image NAME@sha256:…` for a build that is not a signed release, or `pbh apply`
after a change of the settings file. The new server never replaces the serving one in place:

1. **Check, before anything changes.** The new server image checks its whole configuration with the settings
   file exactly as it would at start (`paperboat-server schema`); a missing or invalid setting stops here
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
   `PAPERBOAT_UPGRADE_HOLD`, `PAPERBOAT_UPGRADE_STEPS` in the file) and moves on only if, at every check (every 5 s), the new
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
| `pbh install` | Add this machine as a node with an install command, or upgrade the node and its systemd service (`paperboat-selfhost.service`). |
| `pbh status` | Show the service state. |
| `pbh logs [--follow] [part]` | Show the logs of the parts on this machine, or of one: `server`, `console`, `admin`, `proxy`, `storage`, `relay`, `edge`, `database`. Bounded by `--lines` and `--since` (the database's log file by `--lines`). |
| `pbh journal [part]` | Size the host journal that keeps the containers' logs (`PAPERBOAT_LOG_MAX_SIZE`, default 32G; `PAPERBOAT_LOG_KEEP_FREE`, default 10G); install runs it too. Named a container part, print its Docker logging as JSON. |
| `pbh restart [part]` | Restart the service, or only one part. |
| `pbh update` | Update to the newest signed release on a server, to the version its server runs on a node, or to `--to`; every stable version stays installable (the dashboard's Update button runs the same steps); shows current → target, asks to confirm, rolls back on failure. On a server: the upgrade above; `--abort`. |
| `pbh doctor` | Check that the parts on this machine run, and with an edge or relay that it can serve public tunnel ports (firewall, connection limits, reachability from the control plane). On the server's own machine the provider's firewall can't be checked: it lists the ports to open there. |
| `pbh uninstall` | Remove the service and containers, keeping identity and configuration unless `--remove-data` is given (it asks first; `--yes` for scripts). |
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
