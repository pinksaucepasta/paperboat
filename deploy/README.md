# Managed control-plane deployment

The control-plane server runs on a host of its own under pbh, exactly as a self-hoster runs it: `pbh install --server`
(below, "Installing the server with pbh", and [helper/README.md](../helper/README.md)); `deploy/release.py` and
`pbh update` upgrade it beside the serving one. There is no other way to run or upgrade it. The database is external
(below). Configuration is one owner-only settings file, `pbh install --server --env-file` (the names the server reads,
`shared/serverenv`; secrets inline or as `NAME_FILE`; the new server checks it before anything changes; helper/README.md
"Install the server"). pbh keeps the secrets in owner-only files under
`/var/lib/paperboat-selfhost/server/secrets` and the keys the server creates once in `server/data` (mode 0600; back
both up: losing `encryption_key` loses what it sealed). Never print the settings file or a secret.

pbh's Caddy owns API and download TLS; the server certificate coordinator owns the public/runtime edge wildcards.
Configure DNS before installing. The release workflow publishes the three
native-qualified CLI binaries to public GitHub Releases, then atomically activates
signed TUF metadata and the product-pinned installer in `/opt/paperboat/releases/current/`, which pbh mounts read-only
into the server and its proxy; the server watches it (`PAPERBOAT_RELEASE_DIRECTORY`) from its next start once
`current/tuf` exists (the production move below copies it there before the install).
Installer and metadata requests reach the server; binary URLs in the signed metadata
point to GitHub. The origin bundle keeps an empty `tuf/targets/` directory. Pairing
custom builds is independent of this publication and needs no server release record.

## Console host

The console and the admin panel run on their own host: `paperboat-console@a.service` or `@b` (:3102, :3103) and `paperboat-admin.service`
(:3101) listen on 172.18.0.1, the gateway of the `pb0` bridge that `console-host/compose.yaml` creates for its Caddy
(`console-host/Caddyfile` names the console and admin domains; ufw allows 22, 80, 443 and `pb0` to 3101-3103). Deploy with
`tools/console-prod.sh` (built on a GitHub runner by the `console-build` action of `release.yml`) and `tools/admin-prod.sh`; both take the host from
the `console_host` development target. A console deploy has no gap: `console-host/swap.sh` starts the free slot, waits until the
proxy reaches it and stops the old slot once its requests are done; the proxy sends requests to the slots that answer. It is reloaded
only when `console-host/Caddyfile` changed: a reload can drop a request that arrives at that moment (Go's HTTP server closes it unanswered).
The proxy writes an origin access log (one JSON line per request with `duration` and `upstream_latency`) to `docker logs paperboat-proxy-1`, capped at 4 x 50 MB (200 MB, oldest file dropped first); Caddy's own log (its errors, such as a 502 from an app, with the request attached) goes to the same container log. Both pass through one filter (the `(redact)` snippet): it removes the Cookie, Authorization, Proxy-Authorization, Referer, Next-Url, Next-Router-State-Tree and Next-Router-Segment-Prefetch request headers and the Set-Cookie, Location, X-Action-Redirect and X-Nextjs-Rewritten-Query response headers, replaces the values of the `code`, `state`, `return_to`, `transaction_id` and `link` query parameters of the logged URI with `REDACTED`, and the device code or GitHub link id in `/api/v1/auth/device/requests/<code>` and `/api/v1/github/native-links/<id>`. So no session cookie, OAuth code/state, CLI device code, edge access transaction id or GitHub link id is kept. It does keep client IP addresses (`remote_ip`, `Cf-Connecting-Ip`, `X-Forwarded-For`), the rest of each URI and the other headers. Query keys match case-sensitively, as the apps read them (lowercase only); a percent-encoded key name (`%63ode=`) is not matched, which only a hand-made request sends (a `return_to` value is replaced whole). `deploy/test_console_caddy.sh` (policy CI job) runs requests carrying each of these through release.yml's pinned Caddy (`caddy:2@sha256:ba5419d5…`), the image `console-host/compose.yaml` runs (the test fails when they differ), and checks both logs.

## Database host

PostgreSQL 17 (PGDG packages) runs on its own host, not in this stack. It listens on loopback and its Tailscale address
only; `pg_hba.conf` admits the `paperboat` role from the server host's Tailscale address only, and ufw allows 5432 only from
that address on `tailscale0` (set `tailscale set --netfilter-mode=nodivert` there, or Tailscale's own rules accept every
tailnet peer before ufw sees them). SSH takes keys only; unattended-upgrades is on. Back up the database with pgBackRest
and pass its restore test before calling this deployment complete ([pgbackrest/README.md](pgbackrest/README.md): the only
database backup).

Build the diagnostics image from its official source using `diagnostics.Dockerfile`:
set `PAPERBOAT_DIAGNOSTICS_MODULE` to the upstream module and
`PAPERBOAT_DIAGNOSTICS_COMMIT` to its reviewed 40-character commit, then supply both
as Docker build arguments. The pinned builder/runtime images and upstream license
are included; no unavailable upstream container tag is required. The entrypoint reads the
mounted credential files and refuses missing or empty credentials. The store runs on a host of its own (pbh's proxy
holds 80 and 443 on the server host); the server reaches it through `PAPERBOAT_DIAGNOSTICS_OBJECT_ENDPOINT` in its settings file.

Install the distribution's `python3-boto3` on the managed VPS and run
`verify-diagnostics.py --endpoint <configured-HTTPS-endpoint> --region <region>
--bucket <bucket> --secrets-directory <protected-directory>`. It creates the private
bucket if absent, checks upload/download, verifies anonymous reads are denied, and
removes its random disposable object. It never prints credentials or payloads.

## Hosted edges and relays are advertised by DNS name

A machine on an IPv6-only network behind NAT64+DNS64 reaches IPv4-only servers only through DNS names (DNS64
synthesizes AAAA for a name, never for an IPv4 literal). Every hosted edge and relay therefore advertises a name:
one name per host, an `A` and an `AAAA` record each (the hosts have global IPv6 and the edge and relay listen on both families by default; a host without IPv6 gets the `A` only), in a zone the operator
controls and outside the preview, tunnel and runtime base domains. The same name serves the edge carrier, the
relay and the public HTTPS listener of that host. Install with `pbh install --endpoint-host <name>`: the carrier
certificate gets the name as SAN and the node registers it; an existing installation refuses a changed
`--endpoint-host`, so a host that advertises its IP is uninstalled and installed again. Without `--endpoint-host` pbh uses the detected
address and, for a global node, the server publishes `node-<id>.<the API host's domain>` for it at pairing (A, and AAAA when it reaches the node
there), keeps it current when the node is paired again at another address, and deletes it with the node. No certificate is needed: the edge
serves its enrolled identity there and the control plane pins it. Check from a
v6-only host: `getent ahostsv6 <name>` returns a `64:ff9b::` address, `pb ping` shows a path.

## Installing the server with pbh

`pbh install --server` (see [helper/README.md](../helper/README.md#install-the-server) for the flags) runs the
server and its Caddy proxy as one systemd service, `paperboat-selfhost.service`, on a host of its own:
`paperboat-server migrate --pre-deploy` must succeed before the server starts, the full `migrate` runs once the server
answers, and the proxy starts last. Caddy serves `api.<domain>` and `get.<domain>` (signed release targets from
`/opt/paperboat/releases/current`, mounted read-only), compresses only the read-only lists, logs `/v1/edge/*` (below);
the server takes client addresses only from Caddy on loopback (`PAPERBOAT_TRUSTED_PROXY_CIDRS`, set by pbh). Upgrades: helper/README.md "Upgrades". The database is external; edges and relays stay on their own hosts (`pbh install
--both`). `--tls internal` gives a private install its own CA instead of Let's Encrypt.

Nodes enrolling with such a server need public IP addresses: a production server refuses to claim a node on a
private address (container or LAN), including with `--tls internal`. The end-to-end claim test therefore runs the
test server in development mode with `PAPERBOAT_SELFHOST_ALLOW_PRIVATE_INGRESS`, labelled as that override.

Moving production from the former Compose stack onto pbh happens once, only on the owner's go:

1. Copy the old `server.env` into an owner-only settings file on the new server host, its `/run/secrets/*` files
   beside it, and point each `*_FILE` at its copy. Drop the names production no longer needs
   (`productionDerived` in `server/internal/config/production_env_test.go`) and pbh's own (`PAPERBOAT_ENV`,
   `PAPERBOAT_HTTP_ADDRESS`, `PAPERBOAT_RELEASE_*`, `PAPERBOAT_TRUSTED_PROXY_CIDRS`, `PAPERBOAT_SENTRY_ENABLED`);
   `TestEveryProductionNameFitsPbhsSettingsFile` checks that everything else fits.
2. Give the diagnostics store (MinIO, above) a host of its own and its HTTPS name.
3. Copy the old `state/` keys into `/var/lib/paperboat-selfhost/server/data` and the old `releases/current` into
   `/opt/paperboat/releases/current`, then `pbh install --server --env-file <file>`.
4. Point `api.` and `get.` at it once it reports ready; stop the old stack after its streams drained.

## Building and deploying images

Every image builds from the repository root as its context (the Go modules reference each other
through `go.work`), taken from the commit being deployed.

**A server, edge, relay or pbh image is built and deployed only from a commit on `origin/main`.** Take every build
context from `deploy/main_commit.py archive <commit>`: it fetches main, refuses (exit 1, no output) any commit
`git merge-base --is-ancestor <sha> origin/main` does not accept, and writes the context. Never feed `docker build` from a
checkout or from `git archive` directly. The sha is the image's `org.opencontainers.image.revision` label and
`--version` prints it (`paperboat-edge <version> (revision <sha>)`).

```sh
C=$(python3 deploy/main_commit.py check <commit>) || exit 1
python3 deploy/main_commit.py archive $C | tar x -C "$dir"
cd "$dir" && docker build --build-arg PAPERBOAT_VERSION=<YYYY.MM.DD.N> --build-arg PAPERBOAT_COMMIT=$C \
  -t <name>:<tag> -f <service>/deploy/Dockerfile .
```

The same check runs in the release workflows and in
`helper/deploy/package-selfhost.sh` (which also refuses a checkout with uncommitted changes). The server and edge hosts
have no git clone, so pbh cannot run it there: `gated-deploy.py` does, from this
checkout (step 6).

**Never build or compile on the server host while a deploy gate or watch runs** (2026-11-16: a server image build on deployment-host ran while `/v1/edge/*` answered in 2-9 s during an edge gate): build the amd64 server image on an x86_64 Docker host (linux-test-vm-2) and move it with `docker save <image> | ssh root@<server host> docker load`; build the arm64 edge and relay images on database-test-host.

`PAPERBOAT_COMMIT` is also the commit that the server's
`GET /v1/server-version` reports, and the image build refuses anything that is not 40 hex. Note the UTC time before the migration runs (the
pgBackRest restore point) and rehearse any new migration against a copy in a scratch PostgreSQL (`deploy/rehearse-migrations.sh`)
before rolling out. Never run test suites against the production database.

Edges are `pbh`-managed. Run, one host at a time, `/usr/local/lib/paperboat-selfhost/pbh install
-relay-image ghcr.io/pinksaucepasta/paperboat/relay:<release> -edge-image
ghcr.io/pinksaucepasta/paperboat/edge:<release>`: pbh pulls the release images itself. Copy an image in
(`docker save | ssh host docker load`) only when the pull fails, and note it in the PLAN Log. Both images must be named, and the installation keeps its ownership and configuration.
After each host, check that its node row heartbeats (`control_tunnel_nodes.last_heartbeat_at`) and
the edge logs show no `route_invalid`/`edge_route_reconcile_failed` before touching the next.
Rolling back is the same command with the previous image tags.

Edge and relay report to GlitchTip only when the host holds `/var/lib/paperboat-selfhost/sentry-dsn` (root-owned,
mode 0600, the project DSN); `pbh` passes its path to the containers it starts, the image build supplies the
release (`paperboat-edge:<version>`). The optional `/var/lib/paperboat-selfhost/sentry-environment` names the GlitchTip
environment (`production` when absent or not a lowercase name). `release.py` writes both files on each region node
without an `install` override, before its `pbh install`: the DSN is the server's own (`PAPERBOAT_SENTRY_DSN` of its settings file, which pbh keeps in `/var/lib/paperboat-selfhost/server/secrets/sentry-dsn` on the server host),
passed on stdin only, and the environment is the region's `sentry_environment` (`production`
by default, or `canary`). With no usable server DSN or a failed write it warns and the release goes on. For a manual
install, write both files by hand before the `pbh install` of the new images: a container whose image did not change
is adopted as it is and would keep running without them. `PAPERBOAT_SENTRY_ENVIRONMENT` is passed only by a node
`pbh` that includes this change (`release.py` does not upgrade `pbh`; an older one still passes the DSN and events are
tagged `production`), and takes effect when the containers are recreated.

**Launch check (every production edge and relay host; do not open to users until it passes).** The DSN is
never printed:

```sh
sudo stat -c '%U %a %s' /var/lib/paperboat-selfhost/sentry-dsn   # root 600, size not 0
for c in $(sudo docker ps --format '{{.Names}}' | grep -E '^paperboat-pbh-.*-(edge|relay)$'); do
  echo "$c $(sudo docker inspect -f '{{range .Config.Env}}{{println .}}{{end}}' "$c" | grep -c '^PAPERBOAT_SENTRY_DSN_FILE=') $(sudo docker inspect -f '{{range .Config.Env}}{{println .}}{{end}}' "$c" | grep -c '^PAPERBOAT_SENTRY_ENVIRONMENT=')"   # 1 1 for each
done
# Send one test error through the real reporter; exit 0 = delivered. Run it for the edge image and the relay image.
sudo docker run --rm -e PAPERBOAT_SENTRY_ENABLED=true -e PAPERBOAT_SENTRY_DSN_FILE=/run/pb-dsn -e PAPERBOAT_SENTRY_RELEASE=<version> -e PAPERBOAT_SENTRY_NODE=<node id> -e PAPERBOAT_SENTRY_ENVIRONMENT=<production|canary> -v /var/lib/paperboat-selfhost/sentry-dsn:/run/pb-dsn:ro <edge image> -report-test; echo "exit $?"
sudo docker run --rm -e PAPERBOAT_SENTRY_ENABLED=true -e PAPERBOAT_SENTRY_DSN_FILE=/run/pb-dsn -e PAPERBOAT_SENTRY_RELEASE=<version> -e PAPERBOAT_SENTRY_NODE=<node id> -e PAPERBOAT_SENTRY_ENVIRONMENT=<production|canary> -v /var/lib/paperboat-selfhost/sentry-dsn:/run/pb-dsn:ro <relay image> -report-test; echo "exit $?"
```

`-report-test` sends exactly one error event and exits without reading any deployment config, opening a listener or
contacting the control plane. Exit 0 means the event was delivered; non-zero means reporting is off (no DSN) or the
send failed or timed out. It prints the support reference to stderr: find the event in GlitchTip by that
support reference and by the `node` tag (the node id; pbh sets it for its containers). Never print the DSN.

A count of 0 means the container started before the file existed: `pbh restart relay` (or `edge`), one host
at a time. Neither component sends an event at startup, so a quiet GlitchTip project does not show that
reporting works; this check does.

**Error logs become events.** Every Error-level log record of the server, edge, relay, `pbh`,
`paperboat-watchdog` and `pb` becomes an error event (`shared/logging`), as do the edge's failed requests and data
carrier streams, unless the code already reported that failure itself. The same off switch as other error reports
turns these off. An event carries no text of the log record: not its message and no attribute value. It is titled
and grouped by source file, line and function, plus the error's cause and type names. One source line
sends 3 events at once and then one per 10 minutes, with the number held back (`suppressed_events`) on the next one.
All log events together are at most 10 in any hour and explicit failure reports at most 20, so 30 error events in
all. `pb`, edge, relay and `pbh` keep these limits across restarts in `sentry-flood.json` beside their state; the
server and `paperboat-watchdog` keep them for the life of the process.

**Every failure report names its cause.** Error events and failure records carry `error_message`: the error's own
text with its values replaced (`shared/redact.ErrorText`), for example `sync durable: lease conflict` or
`dial tcp 203.0.113.7:443: connection refused`, at most 200 bytes. **IP addresses are kept**, as in Tailscale's logs.
So are Paperboat's own record IDs (a listed kind such as `machine_`, `preview_`, `route_` or `support_` and a UUID),
the programs' error codes and Go package and function names (a short `package.function` of another module only in a
stack frame or as an error's prefix, and never with a host name's ending such as `.lan`). Otherwise only words of the programs' own error wording
are kept (`shared/redact/errorwords.txt`). The excerpt of a refused edge control request goes through the same
redactor. Credentials and
tokens, email addresses and the user name in a home directory path (`/home/<user>`, `/Users/<user>`,
`C:\Users\<user>`) are replaced, and so are other file path parts that are not the system's or the programs' own,
URLs (all but the scheme and an IP host), host names, identifiers, long numbers and quoted values. Any other word,
such as the name of a tunnel, workspace or machine, becomes `<redacted>`. A name that is itself one of those words
cannot be told apart from the wording. After adding
error strings, error codes or packages worth reading in reports, run `tools/error-words.py` and review what it adds.

Events from one process can be linked to each other. A `pb` log event without a support reference of its own carries
the process's support reference (the one that process prints), and server, edge and relay records logged under a
request or service reference carry that one.

## Release deploy (one command, every step gated)

One command on oracle runs the whole release and exits: **`python3 deploy/release.py <version>`** (from a checkout of
origin/main; config `~/.config/paperboat-release/release.json`). Oracle is a stable local process, so it may wait on
GitHub runs for hours; no GitHub job waits for it or connects to our hosts. Phases, in order (`deploy/release_chain.py`):

1. **ci**: main's HEAD must have a fully green `CI` check (macOS, Windows, every CircleCI job); it is waited for (60 min at most) and a red one refuses (exit 3). Nothing is tagged before.
2. **tag**: the annotated tag `<version>` on HEAD, pushed. The tag's Release workflow runs in parallel the five platform builds
   (kept as artifacts for 30 days), the server/relay/edge images (ghcr), `ci-gate` (reads the commit's CI verdict; nothing is
   re-run), `rehearsal` (`tools/circle-test.sh release`, status `paperboat/release-rehearsal`) and `skew` (`tools/circle-test.sh
   skew`: the previous release's pb/edge/relay/pbh and server against this commit, client and schema skew, on a CircleCI machine
   with Docker and PostgreSQL; status `paperboat/skew-check`; both skipped when already green, skew skipped with the repository
   variable `PAPERBOAT_SKEW_GATE=off`, pre-launch only). Only when all of them are green, `draft-release` creates the DRAFT release
   (qualified bytes, signed SHA256SUMS, file schemas). The run ends; nothing is public.
3. **build**: release.py polls that run until it ends and requires it green.
4. **deploy**: the steps below with the run's images (ghcr, by tag) and `pb-linux-*` artifacts; the server host pulls the private
   server image with oracle's GitHub login for the length of the deploy. Red: that step is rolled back, the draft stays unpublished,
   exit 1/2/3.
5. **fleet**: `tools/check_fleet_deployed.py`: the public version endpoints (server `/v1/server-version`, each region's edge
   `/version` on its infrastructure host and relay `/version` on the WSS port, console `/api/version`; the repository variable
   `PAPERBOAT_FLEET` lists them) must all report the tag's commit. Edge and relay entries need `"insecure": true`: both serve their own enrolled certificate, not a public one.
6. **publish**: the draft is made public (`gh release edit --draft=false --latest=false`), then the publish run (`release.yml`
   action=release with the tag and the tag-push run) is dispatched and waited for. It requires the tag run's jobs green and the
   fleet check, then signs the TUF metadata **fresh at go-live** (its targets/snapshot/timestamp versions chain on the live origin,
   the origin refuses a bundle that does not advance it, and `tuf-refresh.yml` re-signs the timestamp every 6 hours, so metadata
   signed at tag time could not be activated), activates it on the origin, marks the release **Latest** and publishes the self-host
   bundle. The release becomes Latest only after the TUF metadata is live: the workflow verifies the public metadata first.

Exit 2 (a rollback or the post-deploy migration failed) is never resumed by itself: a person acts first.
Every phase's result is in `~/.local/state/paperboat-release/release-<version>.json`; running the same command again resumes
where it stopped (a finished phase is not repeated; after the server was promoted, the deploy resumes at the regions that are
not done). Dispatching the publish run by hand is always safe too. Secrets of the chain: the environment `production`
secrets of the CircleCI checks (`CIRCLECI_TOKEN`, `CIRCLECI_PROJECT`, `CIRCLECI_DEFINITION`) and the variable `PAPERBOAT_FLEET`.

The skew check before the CLI publishes (`paperboat/skew-check`, see `release.yml`) is on by default. Pre-launch only,
the repository variable `PAPERBOAT_SKEW_GATE=off` skips it and the job logs `skew gate off: pre-launch zero-compat`;
delete the variable at launch (CHECKLIST.md "R. Release safety").

The deploy command (see "Building and deploying images" for the images):

```sh
python3 deploy/release.py --config ~/.config/paperboat-release/release.json --commit <sha> \
  --server-image paperboat-server:<version> --relay-image <relay ref> --edge-image <edge ref> --pb-dir <dir>
```

`--pb-dir` holds the release's Linux pb for both arches, `pb-linux-amd64` and `pb-linux-arm64`: the tag-push run's
candidate artifacts (`gh run download <run> -n paperboat-candidate-product-linux-<arch> -D <dir>`, once per arch: one name per
call puts the file directly in `<dir>`), the files `release-publication` later signs into SHA256SUMS unchanged. Their sha256s are kept in the release state;
compare them with the published SHA256SUMS after the CLI publish.

It takes the deploy lock, then runs these steps in order. A red step rolls back that step and stops; nothing goes further.
The state (each step's result, the restore point, each region's previous images) is kept in
`~/.local/state/paperboat-release/<sha>.json`.

| Step | What it does | Red means |
|---|---|---|
| backup | the `pgbackrest` command on the database host: `check` (WAL archiving reaches the off-site repository now), then `info`: the stanza is ok and its newest backup ended under 48 h ago, so the restore point can be restored | stop, nothing changed |
| migrations | `migration_check.py <serving commit> <release commit>` on the migrations new since the serving server's commit | stop, nothing changed |
| clients | on every `canary_machines` container (`{"host": <ssh target or local>, "container": <name>}`), `pb-linux-<arch>` from `--pb-dir` by the container's `uname -m` (x86_64, aarch64; any other is red), checked by sha256 after the copy, `./pb install` as `pbt` (as `tools/probe/canary-setup.sh`), then `/usr/local/bin/pb version --json` must name the release commit; every machine is tried and every failure named. Before the switch: builds are not compatible, so a canary left on the old pb fails against the new server (2026.12.05.2: the account canary's pair, right after promote). Prior art: Teleport keeps clients on the server's own version (`lib/automaticupgrades/channel.go` GetVersion) | nothing else changed; machines already upgraded stay on the new pb and run red against the serving server until the next release or a manual reinstall |
| server | the server image is pulled on `server_host` and its revision label must be the release commit, then `pbh update --server-image <image> --hold <upgrade_hold_seconds>s --steps <upgrade_steps>` (helper/README.md "Upgrades": restore point logged, pre-deploy migrations, the new server beside the serving one, `Paperboat-Route: next` requests to it, then each share of users for one hold with zero new-server 5xx, then 100 %, the old one drained and stopped, then the post-deploy migrations). While pbh runs, every vantage and the server 5xx count since the step started are checked each `interval` | `pbh update --abort`: every request back to the serving server, the new one stopped; red after pbh's switch (the new server serves) stops the release, fix forward |
| regions | India, then EU, then US: the node's Sentry DSN and environment files (region key `sentry_environment`: `production` or `canary`; skipped for a region with an `install` override), then both images must carry the release commit as their revision label, then `pbh install` of the new relay and edge, then the other regions' vantages (`status_report.py --check`) are retried until one round is green (`settle_seconds`: a new node reaches the canaries' signed relay sets and resolvers late), then stay green for `region_seconds` | that region gets its previous images back; later regions are untouched |
| console | `PB_CONSOLE_COMMIT=<sha> tools/console-prod.sh`: the new slot starts beside the old one and takes over once it answers; else the old one stays | reported; the old slot serves |

Exit 0 done, 1 red and rolled back, 2 a rollback or a post-deploy migration failed (act by hand), 3 refused before any
change. The config (`release.example.json` lists every key; keep the real one outside the checkout) names the hosts,
the API host name, the commands, the upgrade steps and the hold times. Nothing in code names a host.

**Migrations: pre-deploy and post-deploy.** During pbh's upgrade the new and the previous server share one database, so a
migration the new one applies must keep the previous server working. A migration whose first line is `-- +paperboat post-deploy` runs
only after the previous server stopped: `paperboat-server migrate --pre-deploy` (before the new server starts) stops before
the first pending one, and the plain `migrate` after the switch runs it. `migration_check.py` refuses, unless marked post-deploy: a dropped
table or column, row DML, a column type change, an added constraint without `NOT VALID`; and a pre-deploy migration
numbered after a post-deploy one. Prior art: [GitLab post-deployment migrations](https://docs.gitlab.com/development/database/post_deployment_migrations/),
[strong_migrations](https://github.com/ankane/strong_migrations), [squawk](https://squawkhq.com).

**Restore to before the release.** Never automatic, never while a server serves. pbh logs `restore point: <UTC time>`
before the first pre-deploy migration, and the release prints it. When a red upgrade leaves pre-deploy migrations behind,
the previous server keeps serving on them (they are additive), and the release repeats that time. Restore only if the
previous server fails because of them: a pgBackRest point-in-time restore to that time ([pgbackrest/README.md](pgbackrest/README.md)
"Restore": check the point, then `sudo systemctl stop paperboat-selfhost` and stop every `paperboat-pbh-*-server-*`
container on the server host, restore, check, then `sudo systemctl start paperboat-selfhost`; the restored schema is the
previous server's own).

### Server setup for releases (once per server host)

1. **Server under pbh.** The server host runs `pbh install --server` (helper/README.md "Server"); the release user may
   run `sudo -n pbh` and `sudo -n docker`. pbh's own Caddy splits traffic during an upgrade, so no canary host name,
   DNS record or Compose file is needed; self-hosters upgrade with the same `pbh update`.
2. **Database host.** pgBackRest set up and its restore test green ([pgbackrest/README.md](pgbackrest/README.md)); the
   release config's `pgbackrest` command runs it as postgres.
3. **Probes.** Each vantage's status probe config already holds HTTP checks of the API host; `status_report.py --check`
   runs every check of that vantage without posting to the status page. The release config's `vantages` hold the ssh target and that command per vantage.
4. **Release config.** Copy `release.example.json` to `~/.config/paperboat-release/release.json` on the build host and
   fill it in (no secrets in it; `sql` is the read-only psql command of `check-edges.sh`).

## Deploy procedure for any worktree (server and edges)

Any worktree may deploy its own server or edge change with this procedure. The order is fixed; skip
nothing. Hosts: the control plane runs on `ssh tester@deployment-host` (`/opt/paperboat`); the two edges are
build-host (`node_fce5a4b8`, the machine the worktrees run on) and database-test-host (`ssh database-test-host`, `node_e8a853d5`).

**1. Gate.** The change is pushed to `main` after `make gate` (or the Go/PostgreSQL tests of the
packages you touched) passed. Database tests run only in the isolated test PostgreSQL on build-host
(`~/bin/lanebtest.sh <srcdir> <go test args>`, a container on `127.0.0.1:55433`), never on the
production database.

**2. Take the deploy lock.** One deploy at a time, server or edge. `gated-deploy.py` (step 6) takes and
releases it for you; take it by hand only for work outside the gate. The lock is a file on deployment-host
that names its owner; `noclobber` makes taking it atomic:

```sh
ssh tester@deployment-host 'set -o noclobber; echo "<worktree> <what> $(date -u +%FT%TZ)" > /opt/paperboat/deploy.lock' \
  || ssh tester@deployment-host cat /opt/paperboat/deploy.lock     # someone else deploys: wait, do not remove it
# ... deploy ...
ssh tester@deployment-host rm /opt/paperboat/deploy.lock             # always release it, also after a rollback
```

A lock older than 45 minutes whose owner worktree is not answering may be removed after checking
`sudo cat /var/lib/paperboat-selfhost/server/status.json` on deployment-host shows no upgrade in progress. pbh runs one upgrade at a time itself, so two
upgrades cannot switch traffic together even if this file is ignored.

**3. Server.** On deployment-host, from a clean checkout of the exact pushed commit (never the working tree):

```sh
V=2026.10.22.N                                   # next free tag: docker images paperboat-server
C=$(python3 deploy/main_commit.py check origin/main) || exit 1   # the commit you deploy, on origin/main
D=$(mktemp -d); python3 <your clone>/deploy/main_commit.py archive $C | tar x -C $D
docker build --build-arg PAPERBOAT_VERSION=$V --build-arg PAPERBOAT_COMMIT=$C \
  -t paperboat-server:$V -f $D/server/deploy/Dockerfile $D        # or copy the archive to deployment-host first
# new migration? rehearse it first in the isolated test PostgreSQL (goose up on build-host's pb-test-pg)
sudo cat /var/lib/paperboat-selfhost/server.json  # PREVIOUS image (images.server): note it
# rehearse first: deploy/rehearse-migrations.sh paperboat-server:$V <commit> (refuses a stale tag)
sudo pbh update --server-image paperboat-server:$V   # logs the restore point first; steps and hold: helper/README.md "Upgrades"
```

pbh runs the pre-deployment migrations, starts the new server beside the serving one and moves traffic step by step;
a red step sends every request back and leaves the serving server untouched. Check the result:
`curl -fsS https://api.pprbt.dev/v1/server-version` must report `$C`, and `/readyz` must be 200.

**4. Edges** (only when `edge/`, `relay/`, `helper/` or shared edge code changed). build-host builds
natively (arm64); database-test-host takes the image by `docker save | ssh database-test-host docker load`. One edge at a time,
build-host first, and wait for its node row to heartbeat before the next:

```sh
sudo docker build --build-arg PAPERBOAT_VERSION=$V --build-arg PAPERBOAT_COMMIT=$C -t paperboat-edge:$V -f edge/deploy/Dockerfile $D
sudo /usr/local/lib/paperboat-selfhost/pbh install --relay-image paperboat-relay:<current> --edge-image paperboat-edge:$V
# check: select node_id,last_heartbeat_at from control_tunnel_nodes; edge logs show no route_invalid
```

If `pbh` itself changed, install the new binary to `/usr/local/lib/paperboat-selfhost/pbh` and
`/usr/local/bin/pbh` first: the old binary regenerates `edge/deployment.json` from its own config on
start and drops new fields. The current tags are in `docker ps` on each edge and in the PLAN Log.

**5. Roll back** at once, without asking, when the new build breaks anything that worked before
(`gated-deploy.py` does this by itself; by hand only for a break it did not see):
`sudo pbh update --server-image paperboat-server:<previous> --force` (pre-deployment migrations are
additive, so the previous server still runs on the new schema; pbh refuses one older than a post-deployment migration
that ran, below; a migration that removes or renames
anything must not be deployed in the same step as the code that needs it). Edges: the same `pbh install`
with the previous tags; roll edges back only after the server is back on the matching version (an edge older than the server is refused: the edge limits heartbeat answer changed in 643706cc4, so a previous edge never becomes ready against a newer server). Release the lock, then tell the worktree that was waiting what happened.

**6. Recheck and smoke.** Every server or edge deploy runs inside the deploy gate (from build-host):
`PROBE='<runs a shell on the paired probe machine>' SQL='<runs read-only psql on the production database,
SQL on stdin, -At>' deploy/check-edges.sh --deploy '<the step 3 or 4 command>' local=<build-host ip> database-test-host=<database-test-host ip>`.
The probe machine must run a `pb` built from `main` (`pb update --from <build>`): a build from before a9f2a2e5f (2026-11-05, host handling of the edge goaway) cannot move to the replacement edge process and shows a 5 s run of 404s on every edge swap (database-test-host, 2026-11-09), whatever the images are. It makes a preview on the probe before the deploy, fetches it through every edge each second during it, and
follows the log of every edge container that runs in the window, the replaced one included. It fails unless
all of these are 0: preview failures, edge control failures, refused host carriers
(`carrier_connection_failed`), host route attach refusals, edge-made 5xx (`edge_http_5xx`), server 5xx
(`support_report_groups`; a 5xx whose handler reported nothing, stage `http_unreported`, is listed under the server line
and does not fail the gate: the header of `check-edges.sh` names the routes), a node whose `paperboat_reporting_enabled` is 0 after the deploy (below), and machines that were enrolled more than `STABLE_MIN` (30) minutes before the deploy, online at its
start and still offline after it settles (a worktree's fresh throwaway container or a machine that blips and returns does
not count; such false positives rolled back edge .30 on 2026-11-16 22:53). A failure means roll
back (step 5). A failure prints each failed request (time, edge, status, duration, path) and keeps the edge logs of the window
in a `/tmp/pb-gate-failed.*` directory (the replaced container's logs go with it; `KEEP_LOGS=1` keeps them on a pass too; only the newest `KEEP_LAST`, default 5, stay); `INTERVAL=0.2` fetches faster than once a second. Without `--deploy` it watches for 30 s. The 2026-11-04 outage (server .3 answer field
rejected by every .2 edge) and the 2026-11-05 edge restart (22 refused carriers, a preview 503, a
machine_offline) both fail it. Its test: `python3 deploy/test_check_edges.py`. Then: public health (`/healthz`, `/readyz`), the `server-version`
commit, one preview created and fetched through each edge, and `docker logs --since 5m` of the active
server container with no new `level=ERROR` family. Then ask maintainer (thread "maintainer — CLI & Linux
devices") for one smoke run against the deployed server, naming the version and what changed. A check that
passed before and fails now is a regression: roll back first, investigate second. Add one PLAN Log
line (rows, commit, image tag) and keep the previous image tag until the smoke run is green.

**Error reporting on managed nodes.** `pbh` passes `PAPERBOAT_REPORTING_REQUIRED=1` to the relay and edge containers
of a `global` claim (needs the new `pbh`, and applies when a container is created, so with the next image). Such a node
without a usable DSN (see `helper/deploy/README.md`, the `sentry-dsn` file or the image's own) serves traffic and
heartbeats as before, but its private `/readyz` (edge `127.0.0.1:7278`, relay `127.0.0.1:7280`) answers 503 with
`reporting_unconfigured`, and it logs `reporting_unconfigured` as an Error every 5 minutes. Launch checklist: on every
managed node `curl -s 127.0.0.1:7278/metrics` and `curl -s 127.0.0.1:7280/metrics` show
`paperboat_reporting_enabled 1`; `check-edges.sh` checks the same and fails on 0. Fix: install the DSN file
(mode 0600), then recreate the containers (next image, or remove them one node at a time; never the only node of a role).

**Canary gate (required for every server or edge switch).** Run the step 6 command through
`deploy/gated-deploy.py` on build-host, which holds the deploy lock from before the switch until the verdict:

```sh
python3 deploy/gated-deploy.py --what 'W4 server 2026.11.11.10 + build-host edge' \
  --commit $C --server-host tester@deployment-host --edge local --edge tester@database-test-host \
  --canary-host root@node-1 --canary-host root@node-2 --canary-host root@node-3 \
  --deploy "PROBE='...' SQL='...' deploy/check-edges.sh --deploy '<the step 3 or 4 command>' local=<ip> database-test-host=<ip>"
```

Name with `--commit` (full sha, repeatable) every commit whose images the command switches to: it refuses (exit 8,
nothing touched, `--force` does not override) unless each is on `origin/main`, and after the command it reads the
revision label of every server, relay or edge image that changed on the listed hosts; one that is not a `--commit`
is rolled back like a failed deploy. It refuses (exit 3) when the production canary is red before the deploy (`--canary-host`: every host that runs a canary controller (today the one probe device), tools/probe/device/README.md; red if any is red, and the post-deploy run is one run on each, `deploy/canary_nodes.py`); `--force '<reason>'` overrides
and writes the reason into the lock. It notes the serving server image and both edges' relay/edge images,
runs the command (check-edges.sh keeps the 5xx, preview and offline checks), then triggers canary runs
until one that started after the switch passes, for up to `--wait` (420) seconds. A failed command or no
green run rolls back every image that changed, server first (`pbh update --server-image <noted> --force`), then each edge with
`pbh install` of the noted images, runs the canary again and reports (exit 1 green again, 2 still red or a
rollback step failed; 0 kept). After a roll passes its readiness gate, pbh removes every relay/edge image except the running one and
the previous one (rollback), never one a container uses and never another repository's image, then runs
`docker builder prune -f`; do not prune edge hosts by hand. Canary images are still built on the region
nodes from /opt/pb-probe/src (pb-browser-canary, ~3.7 GB plus build cache); moving that build to CI is
open. Tests:
`python3 deploy/test_gated_deploy.py`.

**Label checks and rollback.** Only a switched image whose revision label was read and is a 40-hex commit that is not a
`--commit` is rolled back. An image or label that cannot be read after 3 tries holds the deploy (exit 9, alert, nothing
rolled back): read the labels by hand (`docker image inspect <image> --format '{{index .Config.Labels "org.opencontainers.image.revision"}}'`)
and decide. When `git fetch origin main` fails the gate refuses (exit 8): wait for GitHub, never deploy around it.

**Emergency rollback (direct path, no main check).** The gate's own rollback and these commands never check a label:
server `sudo pbh update --server-image <previous image> --force`; edge
or relay host `sudo pbh install --relay-image <image> --edge-image <image>`.

### Migrations and rollback

Migration downs are not rollbacks and never run in production. A rollback after migrations works only when the
previous server works on the new schema: expand/contract ([GitLab post-deployment
migrations](https://docs.gitlab.com/development/database/post_deployment_migrations/),
[strong_migrations](https://github.com/ankane/strong_migrations)). 2026-11-21 07:54 IST: the gate rolled the
server back to .917 after migrations 477-490 had run; .917 could not serve on 490 (503s, edge 401s).

- `pbh update --server-image <older>` asks both images for their schema (`paperboat-server schema`) and refuses
  (exit 3, nothing changed) when the database holds a post-deployment migration the older server predates, unless
  `--schema-skew-ok` is given.
- `gated-deploy.py` passes `--schema-skew-ok` only when the commit status `paperboat/schema-skew/<previous
  commit, 12 chars>` on the new server's commit is `success`. Otherwise the new server keeps serving, edges still
  roll back, an alert goes to the canary's `alerts.log` and `CANARY_ALERT_THREAD`, and the gate exits 6:
  roll forward with a fix.
- With `PAPERBOAT_HEALTH_REPORT_URL` (the server's origin) and `PAPERBOAT_HEALTH_REPORT_TOKEN_FILE` set (a mode-0600
  file holding the server's write-only `PAPERBOAT_HEALTH_REPORT_TOKEN`; no operator login), every gated deploy reports its outcome; an automatic rollback, or a server kept on the migrated schema, is an
  alert in the admin bell until the next deploy that stays.
- `SKEW_CHECK_PUBLISH=1 tools/device-smoke/skew_check.sh <previous release>` publishes that status (its schema
  stage runs the previous release's own server and `TestE2ECore` on a database migrated to HEAD), and its
  overall `paperboat/skew-check`, which release.yml requires, fails when the schema stage fails.
  `SKEW_CHECK_ONLY=schema` runs only the schema stage.

To pass the schema stage: **expand now, contract one deploy later.** Add columns nullable or with a default,
add tables and indexes, add constraints `NOT VALID`; keep writing every column the previous server reads.
Renames are add-new + dual-write + backfill, then drop the old one a deploy later. Drop a column, table or
function, tighten `NOT NULL`, or change a type only in a later deploy, after the server that read it is gone
(the previous release no longer reads it). Seeded rows the previous server inserts must satisfy every new
constraint.

**Edge control access log.** The API site logs every `/v1/edge/*` request at the proxy (pbh's Caddyfile, `log edge_control`):
JSON in the proxy's data volume, `/data/access/edge-control.log` inside the `paperboat-pbh-*-proxy` container,
rotated at 20 MiB, 100 files, 7 days; request and response headers and TLS fields are dropped. When an edge logs `edge_control_request_failed` and the server has no line for it, this log shows
whether Caddy answered (status, upstream, duration) or the request never arrived:
`sudo docker exec <proxy container> sh -c 'tail -n 200 /data/access/edge-control.log' | grep -v '"status":200'`.

## Production canary

The canary units (`paperboat-canary`, `paperboat-canary-account`) and the progress page run from `~/canary-main`, a clean detached worktree of `origin/main`, never the shared checkout; after a push that touches them: `git -C ~/canary-main fetch && git -C ~/canary-main checkout --detach origin/main` (the progress page also needs a restart).

A user unit on build-host (`deploy/paperboat-canary.{service,timer}` in `~/.config/systemd/user/`) runs
`tools/probe/canary.py` every minute: `pb exec` both ways, `pb ssh` with a command, one managed ENV value delivered to the peer's exec (`env_exec`; `CANARY_ENV_NAME`/`CANARY_ENV_VALUE` in the env file name the value set once in the pair's workspace), a file send checked in
the receiver's Inbox, a new preview and the permanent canary tunnel, each fetched through every edge
address in DNS, between two dedicated machines: `canary-a` (container `pb-canary-a` on build-host, also the
origin) and `canary-b` (container `pb-canary-b` on database-test-host). build-host because the deploys are run from it and
the gate reads the canary's state locally, and it is not the control-plane host, so a server outage cannot
take the prober down with it. Results: `~/.local/state/paperboat-canary/` (`history.jsonl`, the last 1440
runs; `status.json`; `alerts.log`), shown as the first card on the progress page and at its `/canary.json`.
After the preview's visit, the canary holds one WebSocket through each `CANARY_EDGES` address to a small echo on that
preview's origin (`tools/probe/ws_origin.py`, `probe_ws.py`): a message every 10 s for 90 s, no reconnect. Step
`ws_<address>` fails on any drop or on an echo that takes over 10 s; its evidence has the UTC time, edge address, close
code, support reference and last echo time, and it alerts on one failure. The holds run beside the other steps, but a
run now lasts at least about 100 s, so with the minutely timer a run starts about every two minutes. An edge switch
that ends open visitor streams fails a hold that is running across it.
With `CANARY_EDGES` (every managed edge address, space separated, in the same env file) the `edges` step also
fetches the canary tunnel at each edge's own address, so an edge that DNS already dropped (heartbeat lost,
provider null-route) still turns the canary red. With `CANARY_TEAM`/`CANARY_TEAM_MACHINE` the `team_exec` step runs
`pb --workspace <team> exec` from `canary-a` to `canary-t` (container `pb-canary-t` on build-host), a machine the team owns
(`pb team machine transfer-to-team`; `share` would leave it personal) with an exact exec grant to the canary account, so a server that breaks team-owned machines
(server .34, 2026-11-16) turns the canary red although personal machines still work.
A preview visit is judged by its first request to each edge address: a retry that serves still fails the `preview` /
`edge_<address>` step (`first_attempt=404, ok after 2.1 s`). Every failed step is kept with its evidence (status,
response headers without Authorization/Cookie/Set-Cookie and other secret-looking ones, first 512 body bytes, support
reference, edge address, UTC time) in `history.jsonl` and `failures.jsonl`. The status page gets such a recovered visit
as a pass. `preview`, `edge_<address>` and `ws_<address>` alert on one failure; for every other access step, a step that fails two runs in a row sends one line to the coordinator thread (`t3 thread send`,
`CANARY_ALERT_THREAD` in the mode-0600 `~/.config/paperboat-canary.env`) and its first pass sends one
recovery line; both also go to `alerts.log`. Set the machines up with `tools/probe/canary-setup.sh`; keep
all four canary containers (`canary-a`, `canary-b`, `canary-t` and the account probe's pair host `pb-canary-pair`) on the same `main` build, upgraded together (copy the binary to
`/home/pbt/pb` in the container, `chmod 0755`, `./pb install` as `pbt`; that copy is only the installer's source, pb itself runs from `/usr/local/bin/pb` as system services behind the operator gate, and after recreating a machine follow `tools/probe/device/README.md`): there is no compatibility between builds, so a
host left on an older build refuses the newer client's streams (canary-t on dev-6e1e23255 refused dev-65dddfdfe's
workspace header, team_exec red 2026-11-16 18:36-18:50 UTC).
**Every server ship upgrades the canary with it**: `deploy/release.py`'s `clients` step installs the release's pb on every
container in the release config's `canary_machines` just before the server switch. A server deployed without release.py
does the same by hand: a `pb` built from the server image's own commit (`~/bin/pb-build.sh <commit>`) on all canary
containers together, then switch the server. pb-canary-pair left on dev-261b23966 failed the account probe's fresh
pair against server .49 ("installing system services", 2026-11-16 23:30 UTC).
A canary on an older client is an old consumer the new server does not serve: server .49 (8200fbeb1 relay membership
grants) with canaries on dev-65dddfdfe and relays .22 turned exec_b_to_a and send_a_to_b red and was rolled back
(2026-11-16 22:00-22:04 UTC). Tell the fleet owner to upgrade the test fleet at the same time.
They are in the shared test account, protected from `cleanup_test_account.py`; never revoke them.
**Account probe** (`tools/probe/account.py`, run by `canary.py --account` from `deploy/paperboat-canary-account.{service,timer}`
every hour, not every minute: WorkOS rate-limits sign-ins and mails new-device alerts): a headless WorkOS password
sign-in to the console, an enrollment token minted with that session, the pair host (container `pb-canary-pair`, made with
`CANARY_SERVER=<api> TOKEN_CMD= tools/probe/canary-setup.sh local pb-canary-pair canary-pair-1 <pb>`) joins as
`canary-pair-<epoch>` and is seen online, the CLI session is revoked and a new `pb auth login` is approved by the browser
session, then the cleanup (CLI logout confirmed by the server, every `canary-pair-*` machine disconnected by exact id
through the console session, which also removes what a killed run left) and the console sign-out (the WorkOS session ends;
`/api/v1/me` answers 401). Steps `signin pair login cleanup signout` appear in `history.jsonl` and alert on their first
failure. Unit environment: `ACCOUNT_RUN` (command prefix running its arguments as the pair host's pb user; no `XDG_RUNTIME_DIR`), `ACCOUNT_SERVER`,
`ACCOUNT_ORIGIN`, `ACCOUNT_EMAIL`, `ACCOUNT_PASSWORD_FILE` (read by the browser script, never printed), `PW_MODULE`, `PW_CHROMIUM`.

**Browser canary** (`tools/probe/browser_canary.py`, CHECKLIST F9-10): the access canary fetches with curl, which the
sign-in of a closed link never meets, so a link that failed for its own owner in a browser stayed green. A user unit on the
browser host (`deploy/paperboat-browser-canary.{service,timer}`, every 5 minutes; a host with Docker and the canary
machine `pb-canary-b`, never the build host) opens the canary tunnel and a fresh preview in Chromium and WebKit through
each `CANARY_EDGES` address (one container per edge, its hosts file pinning the link hosts), signed out (must end on the
app: the canary account's links are open to anyone) and as the owner (must end on the app), then checks that the console API does not call a link "Live" or
"Healthy" while its visitors got a 5xx, including the canary machines' other previews. Steps `browser_*`; a failed visit
keeps its hop chain, status, support reference and a screenshot (`shots/`, the newest 60). The owner's session is kept
between runs; a password sign-in happens only when it is gone, at most one in 30 minutes.
Install on the browser host, under `~/paperboat-browser-canary`: `tools/probe/{browser_canary.py,browser_canary.mjs,canary.py}`,
`deploy/health_report.py` and `pw/node_modules/playwright-core` (the version of the image in `browser_canary.py`); the two
units in `~/.config/systemd/user/`; and, in `~/.config/paperboat-browser-canary/` (mode 700), the files `email` and
`password` (mode 600: the canary account's, `ACCOUNT_EMAIL`/`ACCOUNT_PASSWORD_FILE` above) and `env` with
`CANARY_TUNNEL_URL`, `CANARY_EDGES`, `CANARY_STATE`, `BROWSER_CANARY_SIGNED_OUT=content` (the canary account's links are open
to anyone: `tools/device-smoke/operator_fixture.py public-links`), `BROWSER_CANARY_CONSOLE` (the console links sign visitors in at),
`BROWSER_CANARY_SECRETS`, `BROWSER_CANARY_RUN` (like `RUN_B`, without ssh; no `XDG_RUNTIME_DIR`) and `BROWSER_CANARY_PW`; then
`systemctl --user enable --now paperboat-browser-canary.timer` (user lingering on). `pb-canary-b` is upgraded with the
other canary containers; after a change to these files, copy them again.
On the probe device the access canary, the browser canary, the account probe and the status probe of every region run as hardened
containers instead of these units: `tools/probe/device/README.md`.
**Alerting:** set `BROWSER_CANARY_SSH=<browser host ssh target>` in the build host's `~/.config/paperboat-canary.env`. Each
access run then collects the newest browser run into the canary state (`browser-history.jsonl`, `status.json`,
`alerts.log`, the alert thread, the admin panel, the progress page); a `browser_*` step alerts on one failure, and no run
for 20 minutes alerts as step `browser`. Browser failures set `browser_red`, not `red`: the deploy gate reads only `red`,
because a browser result that is minutes old would refuse or roll back the deploy that fixes it.
A canary report the admin panel refuses or drops three runs in a row alerts once and sets `health_push_red`, also never `red`.

Not covered yet: the browser terminal attach (needs a signed-in browser), a machine behind NAT or forced
onto the relay (both canaries are on public cloud hosts and usually connect directly), macOS and Windows
canaries.

## Production host capacity alerts

On the production canary runner, add `CANARY_RESOURCE_HOSTS` to
`~/.config/paperboat-canary.env`. List the production control plane, database,
and every managed edge and relay host, using one entry per physical or virtual
host. Use `local` for the runner itself and existing noninteractive SSH
destinations for the others. The control plane, the database and the console each have their own host, so the current
inventory is `CANARY_RESOURCE_HOSTS="root@coolify root@db root@console local"` plus the managed edge hosts.
The SSH user needs Python 3 and read access to the host's Linux counters.

Install `paperboat-host-resources.service` and `paperboat-host-resources.timer`
from this directory in `~/.config/systemd/user/`, then run
`systemctl --user daemon-reload` and
`systemctl --user enable --now paperboat-host-resources.timer`. Check
`journalctl --user -u paperboat-host-resources.service` for sampling errors.

The timer checks memory in use, CPU busy time between samples, each persistent
local filesystem, and allocated file descriptors against the host's capacity.
The policy in `host_resources.py` fires at 80% (warning) or 90% (critical) for
three minutes and clears each level five percentage points below its trigger.
The runner also pushes the latest of both with that token (`PAPERBOAT_HEALTH_REPORT_URL` and
`PAPERBOAT_HEALTH_REPORT_TOKEN_FILE`, as for the gated deploy) so the admin panel's
Servers > "Hosts & canary" tab shows each host's percentages and the canary's state, and its notices bell lists
the open alerts. A report older than five minutes is itself an open alert. Transitions go to the canary's `alerts.log`, its
`CANARY_ALERT_THREAD`. A host whose sample fails three times in a row
is reported once as UNKNOWN (and RECOVERED when sampling works), so a broken ssh key cannot silence it. Resource status is kept in `host-resources.json` in
the canary state directory.

## Database backup checks

`tools/probe/backup_check.py`, run every 5 minutes by `paperboat-backup-check.service` and `.timer` (user units on the
canary host, installed like the host capacity ones), reads the database host over ssh (`BACKUP_CHECK_HOST` in
`~/.config/paperboat-canary.env`; a new variable, so the old `backup_watch.sh` keeps its own `BACKUP_DB_HOST` until it is removed) and alerts through `canary.send_alert`: `alerts.log`, the status Worker and
`CANARY_ALERT_THREAD`. It replaces `pgbackrest/backup_watch.sh`: a failed backup, a dead Storage Box or an expired key must reach
someone before `pg_wal` fills the disk and Postgres stops. Thresholds are `LIMITS` at the top of the file, nowhere else:

| Alert | Fires when |
|---|---|
| `backup_archiver` | `pg_stat_archiver.last_failed_time` is newer than `last_archived_time` (or nothing was ever archived), `failed_count` grew by 3 since the last check (one healed blip stays quiet), or no WAL was archived for 60 min (`archive_timeout` forces a switch only after a write) |
| `backup_wal` | `pg_wal` is above 20% of its filesystem (a disk filling with data is the host capacity alert, 90% critical) |
| `backup_fresh` | `pgbackrest info` reports a problem, the newest backup (full or diff) is older than 30 h (daily + 6 h), or the newest full is older than 8 days (weekly + 1 day) |
| `backup_check` | the host could not be read in 3 checks in a row (a single ssh blip stays quiet) |

Each change alerts once (`canary RED: <check> (<host>): <what>`), `STILL RED` every 6 h, `RECOVERED` once. Tests:
`tools/probe/test_backup_check.py` (fixed samples, no host).

**Read-only access on the database host** (once, on the operator's go; the check changes nothing there and no backup secret
leaves it: it ships its own source over ssh and gets back numbers and timestamps only). A dedicated unix user, a same-named
Postgres role that is only `pg_monitor`, and sudo for the one `pgbackrest info` command; put its ssh key in
`BACKUP_CHECK_HOST=pbmonitor@<db>`:

    useradd -m -s /bin/bash pbmonitor
    install -d -m 700 -o pbmonitor -g pbmonitor ~pbmonitor/.ssh
    # the canary host's public key, locked to the one command it runs (it sends this script on stdin):
    echo 'restrict,command="python3 - --sample" <canary host public key>' > ~pbmonitor/.ssh/authorized_keys
    chown pbmonitor: ~pbmonitor/.ssh/authorized_keys && chmod 600 ~pbmonitor/.ssh/authorized_keys
    sudo -u postgres psql -c 'create role pbmonitor login' -c 'grant pg_monitor to pbmonitor'
    echo 'pbmonitor ALL=(postgres) NOPASSWD: /usr/bin/pgbackrest --stanza=paperboat info --output=json' > /tmp/pbmonitor.sudoers
    visudo -cf /tmp/pbmonitor.sudoers && install -m 0440 /tmp/pbmonitor.sudoers /etc/sudoers.d/pbmonitor; rm -f /tmp/pbmonitor.sudoers

Not covered: a failed `verify` or monthly `restore-test` (cron since the one-wrapper change; their output is in
`/var/log/pgbackrest/paperboat-backup.log`). A failed backup shows as `backup_fresh` within 30 h.

Install the units like the others (`cp deploy/paperboat-backup-check.* ~/.config/systemd/user/`, `systemctl --user daemon-reload`,
`systemctl --user enable --now paperboat-backup-check.timer`), then prove it live: `systemctl --user start paperboat-backup-check`
exits 0 and `~/.local/state/paperboat-canary/backup-check.json` shows `"misses": 0`. **These checks must be live before the old
`pgbackrest-*.timer`, `paperboat-restore-test` and `paperboat-backup-watch` units are removed.**

## Server, edge and relay logs

One rule, owned by pbh (`helper/internal/containers/logdriver.go`), for the server, edge and relay containers. Every
deploy recreates a container, and Docker deletes a container's json-file logs with it, so the logs go to the host
journal through Docker's `journald` driver (`tag=paperboat-server`, `paperboat-edge`, `paperboat-relay`). pbh sizes
that journal by size only, like a dashcam: the oldest lines go first, with no age limit, and the journal never takes
its disk below a free-space floor. It writes `/etc/systemd/journald.conf.d/90-paperboat.conf` (`Storage=persistent`,
`SystemMaxUse`, `SystemKeepFree`, `MaxRetentionSec=0`, `SystemMaxFiles` at one file per 8 MiB of cap so the file
count never binds first: journald's default of 100 files held only 5 GiB, 2.2 days, of a 32 GiB cap on 2026-12-14,
with 56 MiB files; and `RateLimitBurst=100000` per 30 s, because dockerd sends every
container's lines and the server bursts far past journald's default) and `/etc/rsyslog.d/00-paperboat.conf`, which
keeps the three tags out of `/var/log/syslog` (journald forwards every line to rsyslog, which stored the server's a
second time, about 1.2 GB a day). It restarts journald or rsyslog only when its file changed.

| Setting | Default | Meaning |
|---|---|---|
| `PAPERBOAT_LOG_MAX_SIZE` | `32G` | the journal's size cap (production wrote about 2.3 GiB a day on 2026-12-14, 83,000 server lines an hour: about 14 days) |
| `PAPERBOAT_LOG_KEEP_FREE` | `10G` | free space the journal always leaves on its disk |

Sizes are bytes or take a `K`, `M`, `G` or `T` suffix. A value set once is kept: a later run without the variable reads
it back from pbh's drop-in, so updates (which run `pbh install` without the operator's environment) keep it. An invalid
value fails the command and changes nothing. pbh warns when a later journald drop-in overrides its values.

- **Edge and relay:** `pbh install` (so every update too) sets the journal up before it starts the containers. The
  self-host installer passes both variables through to it (`PAPERBOAT_LOG_MAX_SIZE=20G` in front of `sh`). To change a
  size later: `sudo PAPERBOAT_LOG_MAX_SIZE=20G pbh journal`; the cap applies at once. `pbh uninstall` removes both files
  and restarts journald; the logs already written stay, under journald's defaults.
- **Server:** `pbh install --server` sets the journal up the same way before it starts the server, and runs every
  server container with the journald driver.
- **Without journald** (or when journald refuses the setting) every container keeps those json files.

Read history, also of replaced containers, with `journalctl -t paperboat-server` (or `-t paperboat-edge`,
`-t paperboat-relay`, `CONTAINER_NAME=<name>`; `IMAGE_NAME` and `CONTAINER_ID` are fields too) and `--since/--until`;
`docker logs` and `pbh logs` still show the current container (Docker 20.10+ dual logging). `sudo pbh journal` prints
the cap, the floor and how much the journal may hold now. A container picks up a new driver when it is next created.

Prior art: NetBird's installer caps every container with `json-file` `max-size`
(`infrastructure_files/docker-compose.yml.tmpl`), Coolify sets `json-file` `10m` x 3 daemon-wide
(`app/Actions/Server/InstallDocker.php`); both lose a container's logs when it is recreated. Teleport logs to stderr
under systemd and reads them with `journalctl -fu teleport` (`docs/pages/zero-trust-access/management/diagnostics/logging.mdx`).
The journal is the one place that is both size-capped and outlives the container.

Not covered by this repository: the database host's PostgreSQL logs (OS logrotate), and GlitchTip's hand-managed
compose project in `/opt/glitchtip`.

## Edge failover

Every workspace is served by an edge set of two edges in distinct failure domains (managed pool, or
its own self-hosted servers; never mixed). What the system does without help:

- an edge whose heartbeat stops is no longer offered for new placement and its DNS addresses drop
  out within the record TTL (60 s);
- after 10 minutes without it, the workspace's set replaces it: a managed workspace takes another
  managed edge, a self-hosted one another selected installation, otherwise it keeps the remaining
  edge (`worker_edge_sets`).

Flood and DDoS layers (spark plan `research-edge-ddos-abuse.md`): provider scrubbing for volume, then
pbh's nftables guard per source address (helper/deploy/README.md), then the edge's per-address and
per-name limits, then byte pacing per publication and account (`edge_ingress_limits`) and, for Free-owned publications, the Free request rates (`edge_ingress_limits.free_requests`). Paperboat-run edges only: a customer-owned self-hosted edge is sent the zero set and enforces none of them. A null-routed
edge drops out of DNS within the 60 s TTL like any other dead edge. Gap (2026-11-11): the managed
pair is build-host and database-test-host, and both run at Oracle Cloud (AS31898), so one provider-wide null-route or
outage takes both; the fallback needs a host at a second provider to close it.

Abuse and takedowns (edge abuse plan 3.6): anyone reports a link with `POST /v1/abuse-reports` (no account;
the marketing form posts there; the abuse mailbox is server config `mail.abuse_mailbox`, served as
`abuse_mailbox` in `GET /v1/client-configuration` for the marketing page and named in takedown mail); operators read `GET /v1/admin/abuse-reports`
and take a hostname down with `POST /v1/admin/publications/{hostname}/block` (`Operator-Reason` = the report id,
body `{"revision":1,"legal":false}`). The server withholds the name's ingress decisions, every edge answers
the fixed takedown page (451 when legal, else 403) within one snapshot poll without contacting the origin, and
the owning account is emailed. `.../unblock` restores it; the row stays as evidence. Target: phishing down
within 1 h of a credible report in working hours, 24 h worst case.

Public Suffix List (prerequisites shipped; the user files the request, with `mail.abuse_mailbox` as the
abuse contact): list the configured preview and
tunnel base domains in the PSL private section, add the `_psl` TXT record the PSL maintainers ask for on
each, and keep wildcard DNS per name. Paperboat sets no cookie on those domains: edge cookies are host-only
`__Host-` cookies (`TestEdgeCookiesAreHostOnly`) and the console lives on its own domain. Once listed,
browsers isolate each name, and Safe Browsing and other blocklists list one name instead of the whole domain.

Checking by hand: `control_tunnel_nodes` (state, `last_heartbeat_at`), `workspace_edge_sets`
(the set per workspace), `edge_dns_publications` (what DNS holds; `failed` rows carry a
`failure_code`). The server trusts forwarded client addresses only from `trusted_proxy_cidrs`: pbh's own proxy on
loopback, which replaces `X-Forwarded-For` with the address that connected to it; pbh sets it, the settings file
cannot.

## Shared endpoint engine: rehearsal plan and chaos-test spec (PLAN.md 3a; no code yet)

**Migration rehearsal (every migration of the series).** Copy production into a scratch PostgreSQL
(`deploy/rehearse-migrations.sh`: a fresh dump restored with `--no-owner`); run `db.Migrate` against it and assert:
goose version, row counts of `tunnels`, `tunnel_routes`, `tunnel_domains`, `tunnel_config_generations` equal the
`endpoints`/`endpoint_routes`/`endpoint_hostnames` counts for kind=tunnel, ids unchanged, every live
`edge_dns_publications` hostname still maps to exactly one endpoint, no orphan certificate distribution, live preview leases
ended with `terminal_state` set. Take the lock-heavy statements (`ALTER`/`DROP` on `user_machines`, `tunnels`,
`preview_leases`) from the 115 experience: a DROP COLUMN on a busy table deadlocked once, so give each such step a
`lock_timeout` and retry the rollout; migrations stay transactional. Keep the previous image running as the rollback target.

**Chaos test (kill one edge mid-traffic).** Fixture: an account edge set of two edges, one agent with 2 carriers per edge,
one preview and one tunnel with an HTTP route and a private_tcp route, a client holding 20 requests per second and one long
stream on each. Steps: (1) stop edge A's process; assert within 15 s the DNS record lists only B, in-flight streams on A
reset (no hang), new requests succeed on B with zero failures after the record change plus TTL; (2) keep A down 10 min
(fake clock): the set replaces A with C, the agent opens carriers to C, assignments appear on C, the record lists B and C;
(3) A returns with a new process epoch: it is not in the set, serves nothing, and its stale assignments are removed on its
first snapshot; (4) kill B instead and repeat; (5) kill the agent's active carrier on one edge: the warm carrier takes the
streams, no route change, no DNS change. Pass criteria: no request fails after convergence, no endpoint is ever listed on
an edge without a ready assignment, no goroutine/stream leak on the edge (leak test), observed state matches desired
within one pull interval. Runs in the isolated test PostgreSQL with in-process edges; the device smoke suite repeats (1) once
against the real pair.

## Public Suffix List entry for the preview/tunnel domain (filed by the owner after the landing page is live)

Browser access works without the listing (host-only `__Host-` cookies plus the edge's same-site request checks);
the listing adds browser-level isolation between previews and needs no code change.

1. Prove control of the domain: add a TXT record `_psl.pprbt.app` whose value is the URL of the pull request
   (`https://github.com/publicsuffix/list/pull/<number>`), in the zone that serves `pprbt.app`.
2. Open a pull request against `publicsuffix/list`, adding `pprbt.app` in the PRIVATE DOMAINS section, in
   alphabetical position, with the block comment:
   ```
   // Paperboat : https://paperboat.cloud
   // Submitted by Paperboat <contact address of the owner>
   pprbt.app
   ```
   Description: what the domain serves (user-controlled preview and tunnel subdomains of one service, so every
   label is a separate security boundary), the organisation's site, that the domain is registered for at least two
   years, and a link to the `_psl` TXT record check (`dig +short TXT _psl.pprbt.app`).
3. Publication takes weeks; browsers pick it up with their releases. Nothing in Paperboat waits for it.

## Pull-request submission gate (R-01)

`tools/push.sh` requires an administrator-enforced protected target, creates an immutable
`submit/<base>/<head>` branch, opens its PR, enables rebase auto-merge, and waits up to
one hour. Exit zero means merged (or no unsubmitted commits); a closed PR or timeout fails.
The shared submission lock preserves worktree ordering and the migration-number check without
force pushes. Fetch the landed tooling before submitting from an older worktree checkout.
`PB_PUSH_BASE` selects a protected throwaway target for testing the same submission path.

The one required check is `CI` (`tools/branch-protection.json`): the `CI` job of `.github/workflows/test.yml`, which is green only when every
CircleCI Linux job (`.circleci/config.yml`: every Go module, the PostgreSQL suites, console, admin, smoke unit tests, policy checks, the end-to-end
core and the skip audit; its `gate` job) and the macOS and Windows jobs passed on the same commit. Both services call the same steps,
`tools/ci-job.sh`. They run on every push to main, to a `batch/**` lane branch and to a `ci/**` branch (`tools/ci-test.sh` pushes one for a worktree's commit). Before this
PR and merge-queue path is switched on (at launch, on the new repository) both need `pull_request` and `merge_group` triggers: today a pull request
would wait forever for `CI`. A red run of test.yml (so also of CircleCI) or nightly.yml on main, and a failed tuf-refresh.yml run, open a
`main is red: <workflow>` issue that `tools/probe/alerts_relay.py` sends to the alert watcher.
PostgreSQL and race checks run on CircleCI, never on build-host. `PB_PUSH_BASE` selects a
protected throwaway target for testing the same submission path.

Prior art: GitHub's [auto-merge requirements](https://docs.github.com/en/repositories/configuring-branches-and-merges-in-your-repository/configuring-pull-request-merges/managing-auto-merge-for-pull-requests-in-your-repository)
and [protected branches](https://docs.github.com/en/repositories/configuring-branches-and-merges-in-your-repository/managing-protected-branches/about-protected-branches):
required checks, administrator enforcement, and linear history. Strict up-to-date checks
are disabled: serialized submissions and the merge queue validate integration without
forcing every worktree to rebase and restart CI after each unrelated merge.
The script refuses an unprotected target because auto-merge there could merge before CI.
The public organization repository supports GitHub's [merge queue](https://docs.github.com/en/repositories/configuring-branches-and-merges-in-your-repository/configuring-pull-request-merges/managing-a-merge-queue).
`branch-protection.sh --apply` installs its rebase queue with no bypass actors, five parallel builds and one PR per merge.
The API requires minimum-group fields: one entry and zero wait make collection inactive.
Required workflows run on both `pull_request` and `merge_group` (the heavy jobs skip on pull requests);
full health jobs run on main. Queue checks have a 60-minute response timeout (hosted runners took up to 5 minutes to pick a job up on 2026-11-11, and a 5-minute timeout ejected the first PR from the queue); each job keeps its own short timeout. Bootstrap order: land tooling, broadcast
the switch to every worktree, then apply the rules. Never enable protection ahead of the tooling.

Canary state has one serialized writer transaction shared by the access and account units.
Each probe clears only its own failing steps; the deploy gate requires aggregate green and a
new access run. Account results live in `account-history.jsonl` and `account_last`, preserving
one-minute access history and the access timestamp used by the deploy gate. Prior art:
Tailscale `ipn/store/stores.go` serializes read/modify/write with a lock and writes through
`atomicfile/atomicfile.go`; the two Python processes use a bounded `flock` for the same ownership.

## Failures by reason (automatic, from every machine)

Every `pb` daemon and CLI built with a reporting address counts its failures by reason and, every
5 minutes and on shutdown, sends the increase since the last upload to GlitchTip as the counter
metric `paperboat.failure.count`. Labels: `component`, `operation`, `stage`, `code`, `cause`,
`outcome` (failed/rejected/canceled), `os`, plus the client's `release` and `environment`. All are
fixed catalog codes (cli/internal/errorreport/fault.go); no email, hostname, path, IP or content.
Health states are sent alongside as the existing `paperboat_runtime_health*` gauges. On by default
in release builds (dev/test builds have no address and send nothing). Users turn crash reports and
counters off together with `pb config set telemetry off` (or `PB_TELEMETRY=0`; the older
`PB_SENTRY_ENABLED=false` still works); `pb status` and `pb doctor` show the current choice. Flip the default in `errorreport.DefaultReportingOn`.

Failures by reason per release in the last hour (GlitchTip → Metrics / Explore, or its API):

- metric `paperboat.failure.count`, aggregation `sum`, time range `1h`
- group by `release`, `operation`, `stage`, `code`, `cause`
- filter `environment:production` (add `os:windows` etc. to split by platform)

Edges and relays send their `/metrics` counters (edge/docs/metrics.json) every 5 minutes as
`*_total_snapshot` gauges tagged `region`/`instance`. These are cumulative per process: for the last
hour take `max - min` per `instance` (a restart resets it: take the sum of increases), e.g.
`paperboat_edge_visitor_errors_total_snapshot` grouped by `status` (404/4xx/5xx) and `code` (the
X-Paperboat-Error code; `other` for unlisted codes, `none` for a 5xx without one),
`paperboat_edge_route_errors_total_snapshot` (by `reason`),
`paperboat_edge_stream_cancellations_total_snapshot`, `paperboat_edge_connector_disconnects_total_snapshot`.
Relays add `paperboat_relay_refusals_total_snapshot` by `reason` (draining, admission_limit,
session_rejected) and `paperboat_relay_drops_total_snapshot` by `reason` (unauthorized, queue_full,
rate_limited, shaping_exhausted, invalid_lease), read the same way.
