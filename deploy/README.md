# Managed control-plane deployment

Run this stack only on the managed VPS. Set immutable image references in the
owner-only `.env`: `PAPERBOAT_POSTGRES_IMAGE` (PostgreSQL 17, the scratch database of `rehearse-migrations.sh`),
`PAPERBOAT_SERVER_IMAGE`, `PAPERBOAT_DIAGNOSTICS_IMAGE` (MinIO), and
`PAPERBOAT_PROXY_IMAGE` (Caddy), and `PAPERBOAT_SERVER_MEMORY_LIMIT` (each server container's memory limit, e.g. `1g`;
unset is no limit; rollout candidates and the release canary get it too). Configure `PAPERBOAT_API_HOST`,
`PAPERBOAT_DOWNLOAD_HOST` and `PAPERBOAT_DIAGNOSTICS_HOST` there too. The proxy container reads these names when it is created: adding
one to a running stack means recreating the proxy (`docker compose up -d --no-deps proxy`), a short cut of every long-lived
stream, so do it in a quiet window and not as part of a server rollout.

Restore owner-only secret files into `secrets/`; keep `server.env` owner-only.
Configure the server's database DSN (`PAPERBOAT_DATABASE_DSN`) with the database host's Tailscale address, the
`paperboat` role and database, every public domain, browser origin, provider secret file,
and certificate reference. Set its listener to `0.0.0.0:8080`. Its diagnostic
object endpoint uses the configured diagnostics HTTPS host. Create the configured
private diagnostics bucket before admitting uploads. Never print Compose's resolved
environment or server secrets.

`docker compose config --quiet` validates composition without printing values.
For initial bootstrap only, `docker compose up -d` migrates the (external) database from the repository schema, and
starts the server only after migrations succeed. Caddy owns API/download/object-store
TLS; the server certificate coordinator owns the public/runtime edge wildcards.
Configure DNS before starting the proxy. The release workflow publishes the three
native-qualified CLI binaries to public GitHub Releases, then atomically activates
signed TUF metadata and the product-pinned installer in `releases/current/`.
Installer and metadata requests reach the server; binary URLs in the signed metadata
point to GitHub. The origin bundle keeps an empty `tuf/targets/` directory. Pairing
custom builds is independent of this publication and needs no server release record.

## Console host

The console and the admin panel run on their own host: `paperboat-console.service` (:3100) and `paperboat-admin.service`
(:3101) listen on 172.18.0.1, the gateway of the `pb0` bridge that `console-host/compose.yaml` creates for its Caddy
(`console-host/Caddyfile` names the console and admin domains; ufw allows 22, 80, 443 and `pb0` to 3100-3101). Deploy with
`tools/console-prod.sh` (built on a GitHub runner by the `console-build` action of `release.yml`) and `tools/admin-prod.sh`; both take the host from
the `console_host` development target.

## Database host

PostgreSQL 17 (PGDG packages) runs on its own host, not in this stack. It listens on loopback and its Tailscale address
only; `pg_hba.conf` admits the `paperboat` role from the server host's Tailscale address only, and ufw allows 5432 only from
that address on `tailscale0` (set `tailscale set --netfilter-mode=nodivert` there, or Tailscale's own rules accept every
tailnet peer before ufw sees them). SSH takes keys only; unattended-upgrades is on. The server host needs the
distribution's `postgresql-client`: `rollout-server.py` reads the applied migration version with `psql`, passing the
server's DSN as libpq variables. Preserve the named volumes and protected secret files during upgrades; do not use
`down --volumes` for ordinary teardown. Back up the database and test a restore before
calling this deployment complete. The self-host installer manages relay/edge
nodes separately; this stack does not provide a self-hostable server.

On the database host, install `backup-database.sh` as `/usr/local/sbin/paperboat-backup-database` and
`paperboat-backup.service` + `paperboat-backup.timer` into systemd, and enable the timer. It publishes a mode-0600 custom
dump atomically into `/var/backups/paperboat` daily, preserving previous backups on failure, and removes dumps older
than 7 days only after a new one succeeded. Take one before a deploy with `ssh <database host> systemctl start paperboat-backup`.

Run `verify-backup.sh <dump-file>` on the database host to restore into a new
`paperboat_restore_test`, verify schema count and migration version, and remove
only the scratch database it created. It refuses an existing scratch database.

Build the diagnostics image from its official source using `diagnostics.Dockerfile`:
set `PAPERBOAT_DIAGNOSTICS_MODULE` to the upstream module and
`PAPERBOAT_DIAGNOSTICS_COMMIT` to its reviewed 40-character commit, then supply both
as Docker build arguments. The pinned builder/runtime images and upstream license
are included; no unavailable upstream container tag is required. Set the resulting
image reference in the protected deployment environment. The entrypoint reads the
mounted credential files and refuses missing or empty credentials.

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

## Managed server upgrades

Use `python3 rollout-server.py --directory /opt/paperboat --image <qualified-image> --commit <sha>` (the image must carry that revision label; `--rollback` is exempt)
for upgrades. Do not replace the serving server with `compose up` or restart the
proxy. The controller runs additive migrations and starts a separate candidate,
checks `/readyz`, then reloads only Caddy's API/download upstreams. Database,
configuration, secrets, certificate state and existing server processes remain.
A failed candidate leaves the serving process untouched; interrupted switching
restores the previous route before retiring anything.

The controller records the serving container in protected `server-rollout.json`.
Old containers stay alive while their namespace has accepted live TCP connections,
including long HTTP responses and control streams. Run `--reap` periodically and
before the next upgrade; it removes an old container only after those connections
finish. Install `paperboat-server-reap.service` and `.timer` in `/etc/systemd/system/`
and enable the timer to perform this check every minute. Each check is bounded;
it retains live connections for the next check. There is no session-killing
retirement deadline. Two retained generations
block the next rollout with an actionable message instead of accumulating processes;
`--rollback --image <previous>` (what `gated-deploy.py` runs) never waits on them.
Caddy retains in-flight HTTP responses during reload; server browser WebSocket
endpoints would additionally need explicit proxy stream preservation before use.
Use `server-rollout.json`'s `active` container for logs/exec after the first rollout,
rather than assuming the bootstrap Compose container still exists.

Changes that remove schema or change wire contracts must preserve the prior serving
version for the drain window. Back up the database before rollout as described above.
This controller upgrades the control plane; edge carrier rolling replacement is a
separate lifecycle and must also retain its admitted streams.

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

The same check runs in `staging.py` (every build, and before it starts any image), in the release workflows and in
`helper/deploy/package-selfhost.sh` (which also refuses a checkout with uncommitted changes). The server and edge hosts
have no git clone, so `rollout-server.py` and `pbh install` cannot run it there: `gated-deploy.py` does, from this
checkout (step 6).

**Never build or compile on the server host while a deploy gate or watch runs** (2026-11-16: a server image build on deployment-host ran while `/v1/edge/*` answered in 2-9 s during an edge gate): build the amd64 server image on an x86_64 Docker host (linux-test-vm-2) and move it with `docker save <image> | ssh root@<server host> docker load`; build the arm64 edge and relay images on database-test-host.

`PAPERBOAT_COMMIT` is also the commit that the server's
`GET /v1/server-version` reports, and the image build refuses anything that is not 40 hex. Take a database backup
(`systemctl start paperboat-backup` on the database host) and rehearse any new migration against a restored copy in the isolated
test PostgreSQL before rolling out. Never run test suites against the production database.

Edges are `pbh`-managed. Run, one host at a time, `/usr/local/lib/paperboat-selfhost/pbh install
-relay-image ghcr.io/pinksaucepasta/paperboat/relay:<release> -edge-image
ghcr.io/pinksaucepasta/paperboat/edge:<release>`: pbh pulls the release images itself. Copy an image in
(`docker save | ssh host docker load`) only when the pull fails, and note it in the PLAN Log. Both images must be named, and the installation keeps its ownership and configuration.
After each host, check that its node row heartbeats (`control_tunnel_nodes.last_heartbeat_at`) and
the edge logs show no `route_invalid`/`edge_route_reconcile_failed` before touching the next.
Rolling back is the same command with the previous image tags.

Edge and relay report to Sentry only when the host holds `/var/lib/paperboat-selfhost/sentry-dsn` (root-owned,
mode 0600, the project DSN); `pbh` passes its path to the containers it starts, the image build supplies the
release (`paperboat-edge:<version>`). The optional `/var/lib/paperboat-selfhost/sentry-environment` names the Sentry
environment (`production` when absent or not a lowercase name). `release.py` writes both files on each region node
without an `install` override, before its `pbh install`: the DSN is the server's own (`server.env`: the `PAPERBOAT_SENTRY_DSN_FILE` secret, else
`PAPERBOAT_SENTRY_DSN`), passed on stdin only, and the environment is the region's `sentry_environment` (`production`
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
send failed or timed out. It prints the support reference to stderr: find the event in Sentry/GlitchTip by that
support reference and by the `node` tag (the node id; pbh sets it for its containers). Never print the DSN.

A count of 0 means the container started before the file existed: `pbh restart relay` (or `edge`), one host
at a time. Neither component sends an event at startup, so a quiet Sentry project does not show that
reporting works; this check does.

**Error logs become events.** Every Error-level log record of the server, edge, relay, `pbh`, `paperboat-backup`,
`paperboat-watchdog` and `pb` becomes an error event (`shared/logging`), as do the edge's failed requests and data
carrier streams, unless the code already reported that failure itself. The same off switch as other error reports
turns these off. An event carries no text of the log record: not its message and no attribute value. It is titled
and grouped by source file, line and function, plus the error's cause and type names. One source line
sends 3 events at once and then one per 10 minutes, with the number held back (`suppressed_events`) on the next one.
All log events together are at most 10 in any hour and explicit failure reports at most 20, so 30 error events in
all. `pb`, edge, relay and `pbh` keep these limits across restarts in `sentry-flood.json` beside their state; the
server, `paperboat-backup` and `paperboat-watchdog` keep them for the life of the process.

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
The state (each step's result, the backup's path, each region's previous images) is kept in
`~/.local/state/paperboat-release/<sha>.json`.

| Step | What it does | Red means |
|---|---|---|
| backup | the `backup` command on the database host (it prints the new dump's path last: `systemctl start paperboat-backup` and the newest dump), then `verify-backup.sh` restores it into a scratch database | stop, nothing changed |
| migrations | `migration_check.py <serving commit> <release commit>` on the migrations new since the serving server's commit | stop, nothing changed |
| canary | `rollout-server.py --canary`: pre-deploy migrations, then `paperboat-server-canary` beside the serving server, at the canary host | canary removed |
| probes | every vantage runs its checks of the API host against the canary host (`status_report.py --check <api> <canary>`), each `interval`, for `probe_seconds` | canary removed |
| traffic | `--canary-weight <share>`: that percent of new API clients, sticky by cookie, for `traffic_seconds`; also red on any server 5xx in `support_report_groups` since the share started | share off, canary removed |
| clients | on every `canary_machines` container (`{"host": <ssh target or local>, "container": <name>}`), `pb-linux-<arch>` from `--pb-dir` by the container's `uname -m` (x86_64, aarch64; any other is red), checked by sha256 after the copy, `./pb install` as `pbt` (as `tools/probe/canary-setup.sh`), then `/usr/local/bin/pb version --json` must name the release commit; every machine is tried and every failure named. Before the switch: builds are not compatible, so a canary left on the old pb fails against the new server (2026.12.05.2: the account canary's pair, right after promote). Prior art: Teleport keeps clients on the server's own version (`lib/automaticupgrades/channel.go` GetVersion) | share off, canary removed; machines already upgraded stay on the new pb and run red against the serving server until the next release or a manual reinstall |
| promote | share off, `rollout-server.py --image` (drained handover), then the post-deploy migrations; the canary keeps running as the next release's canary slot | the previous server keeps serving, canary removed; a failed post-deploy migration stops the release with the new server serving (fix forward) |
| regions | India, then EU, then US: the node's Sentry DSN and environment files (region key `sentry_environment`: `production` or `canary`; skipped for a region with an `install` override), then both images must carry the release commit as their revision label, then `pbh install` of the new relay and edge, then the other regions' vantages (`status_report.py --check`) are retried until one round is green (`settle_seconds`: a new node reaches the canaries' signed relay sets and resolvers late), then stay green for `region_seconds` | that region gets its previous images back; later regions are untouched |
| console | `PB_CONSOLE_COMMIT=<sha> tools/console-prod.sh`: the slot swap keeps the old slot when the new one does not answer | reported; the old slot serves |

Exit 0 done, 1 red and rolled back, 2 a rollback or a post-deploy migration failed (act by hand), 3 refused before any
change. The config (`release.example.json` lists every key; keep the real one outside the checkout) names the hosts,
the API and canary host names, the commands, the share and the hold times. Nothing in code names a host.

**Migrations: pre-deploy and post-deploy.** The canary and the previous server share one database, so a migration the
canary applies must keep the previous server working. A migration whose first line is `-- +paperboat post-deploy` runs
only after the promote: `paperboat-server migrate --pre-deploy` (canary and rollout) stops before the first pending one,
and the plain `migrate` after the switch runs it. `migration_check.py` refuses, unless marked post-deploy: a dropped
table or column, row DML, a column type change, an added constraint without `NOT VALID`; and a pre-deploy migration
numbered after a post-deploy one. Prior art: [GitLab post-deployment migrations](https://docs.gitlab.com/development/database/post_deployment_migrations/),
[strong_migrations](https://github.com/ankane/strong_migrations), [squawk](https://squawkhq.com).

**Restore from the release backup.** Never automatic, never while a server serves. When a red canary leaves pre-deploy
migrations behind, the previous server keeps serving on them (they are additive), and the release prints the backup's
path. Restore only if the previous server fails because of them: stop every server container on the server host
(`server-rollout.json`'s active and retired ones, and `paperboat-server-canary`), then on the database host run
`restore-database.sh <dump>` (install it as `/usr/local/sbin/paperboat-restore-database`). It refuses while the
application role (`PAPERBOAT_DATABASE_ROLE`, default `paperboat`) holds a connection, restores into a scratch database,
and swaps both names in one transaction, keeping the old one as `<database>_before_<time>`. Then start the previous
image with `rollout-server.py --rollback --schema-skew-ok --image <previous>` (the restored schema is that server's own).

### Server setup for releases (once per server host)

1. **DNS and TLS.** Add an `A` (and `AAAA`) record for the canary host name (for example `canary-api.<your domain>`) to
   the server host, like the API host. Caddy gets its certificate on first request, as for the other names.
2. **Configuration.** Add `PAPERBOAT_CANARY_API_HOST=<canary host name>` to the stack's `.env`, copy `Caddyfile`,
   `compose.yaml`, `rollout-server.py` and `canary-route.caddy` (the "canary off" file) into `/opt/paperboat`, then
   recreate the proxy once in a quiet window (`docker compose up -d --no-deps proxy`; it cuts long-lived streams).
   The Caddyfile imports `canary-route.caddy` into the API upstream. `rollout-server.py --canary-weight N` rewrites it in
   place and reloads Caddy: `to paperboat-server-canary:8080` with `lb_policy cookie pb_server { fallback
   weighted_round_robin <100-N> <N> }`: a client with the cookie stays on its server, a new one is placed by weight, and a
   WebSocket stays on the server it opened on ([Caddy load balancing](https://caddyserver.com/docs/caddyfile/directives/reverse_proxy#load-balancing)).
   Clients without a cookie jar (the CLI) are placed per request; their requests are stateless against one database.
3. **Database host.** Install `backup-database.sh`, `verify-backup.sh` and `restore-database.sh` as
   `/usr/local/sbin/paperboat-{backup,verify-backup,restore}-database` (the backup service as in "Database host").
4. **Probes.** Each vantage's status probe config already holds HTTP checks of the API host; `status_report.py --check
   <api host> <canary host>` runs those against the canary without posting to the status page, and `--check` alone runs
   every check of that vantage. The release config's `vantages` hold the ssh target and that command per vantage.
5. **Release config.** Copy `release.example.json` to `~/.config/paperboat-release/release.json` on the build host and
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
`docker ps` on deployment-host and `python3 /opt/paperboat/rollout-server.py --directory /opt/paperboat --reap`
show no rollout in progress. `rollout-server.py` also holds its own `server-rollout.lock`, so two
rollouts cannot switch traffic together even if this file is ignored.

**3. Server.** On deployment-host, from a clean checkout of the exact pushed commit (never the working tree):

```sh
V=2026.10.22.N                                   # next free tag: docker images paperboat-server
C=$(python3 deploy/main_commit.py check origin/main) || exit 1   # the commit you deploy, on origin/main
D=$(mktemp -d); python3 <your clone>/deploy/main_commit.py archive $C | tar x -C $D
docker build --build-arg PAPERBOAT_VERSION=$V --build-arg PAPERBOAT_COMMIT=$C \
  -t paperboat-server:$V -f $D/server/deploy/Dockerfile $D        # or copy the archive to deployment-host first
ssh <database host> systemctl start paperboat-backup              # always, before the migration runs
# new migration? rehearse it first in the isolated test PostgreSQL (goose up on build-host's pb-test-pg)
docker inspect --format '{{.Config.Image}}' $(python3 -c "import json;print(json.load(open('server-rollout.json'))['active'])")   # PREVIOUS image: note it
python3 rollout-server.py --directory /opt/paperboat --image paperboat-server:$V --commit <the commit it was built from>
# rehearse first: deploy/rehearse-migrations.sh $V <commit> (refuses a stale tag)
python3 rollout-server.py --directory /opt/paperboat --reap        # before the next deploy
```

The rollout runs additive migrations, starts a candidate, waits for `/readyz` and only then switches
Caddy; a failed candidate leaves the serving process untouched. Check the result:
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
`python3 rollout-server.py --directory /opt/paperboat --image paperboat-server:<previous>` (migrations are
additive, so the previous server still runs on the new schema; a migration that removes or renames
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
is rolled back like a failed deploy. It refuses (exit 3) when the production canary is red before the deploy (`--canary-host`: every node that runs a canary controller, tools/probe/anvit/README.md; red if any is red, and the post-deploy run is one run on each, `deploy/canary_nodes.py`); `--force '<reason>'` overrides
and writes the reason into the lock. It notes the serving server image and both edges' relay/edge images,
runs the command (check-edges.sh keeps the 5xx, preview and offline checks), then triggers canary runs
until one that started after the switch passes, for up to `--wait` (420) seconds. A failed command or no
green run rolls back every image that changed, server first (after `--reap`), then each edge with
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
server `python3 /opt/paperboat/rollout-server.py --directory /opt/paperboat --rollback --image <previous image>`; edge
or relay host `sudo pbh install --relay-image <image> --edge-image <image>`. On staging, `staging.py edge|relay <image>`
refuses an image off main except the one that container ran immediately before (recorded in
`~/<staging dir>/<container>.previous-image`), which it starts with a loud warning. Images built before the main gate
may carry no revision label (or a branch commit): staging refuses those except as that immediate rollback; in prod use
the direct path above.

### Migrations and rollback

Migration downs are not rollbacks and never run in production. A rollback after migrations works only when the
previous server works on the new schema: expand/contract ([GitLab post-deployment
migrations](https://docs.gitlab.com/development/database/post_deployment_migrations/),
[strong_migrations](https://github.com/ankane/strong_migrations)). 2026-11-21 07:54 IST: the gate rolled the
server back to .917 after migrations 477-490 had run; .917 could not serve on 490 (503s, edge 401s).

- `rollout-server.py` records the applied goose version before and after `migrate` in `server-rollout.json`
  (`schema`, and `migrated_from` when the deploy changed it). `--rollback` of a server whose deploy migrated
  refuses (exit 3, nothing changed) unless `--schema-skew-ok` is given.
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

**Edge control access log.** The API site logs every `/v1/edge/*` request at the proxy (`deploy/Caddyfile`, `log edge_control`):
JSON in the proxy's data volume, `/data/access/edge-control.log` inside `paperboat-proxy-1`
(`/var/lib/docker/volumes/paperboat_proxy_data/_data/access/` on the host), rotated at 20 MiB, 5 files, 7 days; request and response headers and
TLS fields are dropped. When an edge logs `edge_control_request_failed` and the server has no line for it, this log shows
whether Caddy answered (status, upstream, duration) or the request never arrived:
`docker exec paperboat-proxy-1 sh -c 'tail -n 200 /data/access/edge-control.log' | grep -v '"status":200'`.
The live `/opt/paperboat/Caddyfile` carries the same block; `rollout-server.py` only rewrites its upstream names.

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
`/home/pbt/pb` in the container, `chmod 0755`, `./pb install` as `pbt`; that copy is only the installer's source, pb itself runs from `/usr/local/bin/pb` as system services behind the operator gate, and after recreating a machine follow `tools/probe/anvit/README.md`): there is no compatibility between builds, so a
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
Free plan sign-in gate never meets, so a link that failed for its own owner in a browser stayed green. A user unit on the
browser host (`deploy/paperboat-browser-canary.{service,timer}`, every 5 minutes; a host with Docker and the canary
machine `pb-canary-b`, never the build host) opens the canary tunnel and a fresh preview in Chromium and WebKit through
each `CANARY_EDGES` address (one container per edge, its hosts file pinning the link hosts), signed out (must end on the
sign-in page) and as the owner (must end on the app), then checks that the console API does not call a link "Live" or
"Healthy" while its visitors got a 5xx, including the canary machines' other previews. Steps `browser_*`; a failed visit
keeps its hop chain, status, support reference and a screenshot (`shots/`, the newest 60). The owner's session is kept
between runs; a password sign-in happens only when it is gone, at most one in 30 minutes.
Install on the browser host, under `~/paperboat-browser-canary`: `tools/probe/{browser_canary.py,browser_canary.mjs,canary.py}`,
`deploy/health_report.py` and `pw/node_modules/playwright-core` (the version of the image in `browser_canary.py`); the two
units in `~/.config/systemd/user/`; and, in `~/.config/paperboat-browser-canary/` (mode 700), the files `email` and
`password` (mode 600: the canary account's, `ACCOUNT_EMAIL`/`ACCOUNT_PASSWORD_FILE` above) and `env` with
`CANARY_TUNNEL_URL`, `CANARY_EDGES`, `CANARY_STATE`, `BROWSER_CANARY_CONSOLE` (the console links sign visitors in at),
`BROWSER_CANARY_SECRETS`, `BROWSER_CANARY_RUN` (like `RUN_B`, without ssh; no `XDG_RUNTIME_DIR`) and `BROWSER_CANARY_PW`; then
`systemctl --user enable --now paperboat-browser-canary.timer` (user lingering on). `pb-canary-b` is upgraded with the
other canary containers; after a change to these files, copy them again.
On the anvit host (the India edge and relay node) the browser canary and the status probe of vantage point B run as hardened
containers instead of these units: `tools/probe/anvit/README.md`.
**Alerting:** set `BROWSER_CANARY_SSH=<browser host ssh target>` in the build host's `~/.config/paperboat-canary.env`. Each
access run then collects the newest browser run into the canary state (`browser-history.jsonl`, `status.json`,
`alerts.log`, the alert thread, the admin panel, the progress page); a `browser_*` step alerts on one failure, and no run
for 20 minutes alerts as step `browser`. Browser failures set `browser_red`, not `red`: the deploy gate reads only `red`,
because a browser result that is minutes old would refuse or roll back the deploy that fixes it.
A canary report the admin panel refuses or drops three runs in a row alerts once and sets `health_push_red`, also never `red`.

Not covered yet: the browser terminal attach (needs a signed-in browser), a machine behind NAT or forced
onto the relay (both canaries are on public cloud hosts and usually connect directly), macOS and Windows
canaries.

**Staging before prod (control plane built 2026-11-11; edge not yet).** `deploy/staging.py` (run from build-host) keeps a staging
control plane on database-test-host: its own Compose project `pb-release-staging` (own PostgreSQL volume, own images, no shared
files with prod), the API at `https://database-test-host.stg.<dev zone>:18443` served by the server itself (regional TLS, a Let's
Encrypt wildcard issued by DNS-01 on the dev zone; the port is inside the 10000-59999 range the host firewall and the
provider allow) and the plain API on database-test-host's loopback `18091`. Subcommands: `build <commit>` (native arm64 image on
database-test-host), `init`, `up <image>`, `seed` (account `usr_staging`, a paid entitlement of 64 seats, a console session),
`enroll <name>` (one enrollment token on stdout, `TOKEN_CMD` for `tools/probe/canary-setup.sh`), `reset` (empty database;
the stored regional certificate is kept so Let's Encrypt duplicate limits are not hit), `status`, `logs`, `down`.
**Staging only ever runs migrations from main.** A branch's migrations can be renumbered before they land, and goose compares only
numbers: on 2026-11-18 staging applied a branch's `421`/`422`, main later reused those numbers, and goose skipped the real
migrations (objects missing). So `staging.py build` refuses a commit that is not an ancestor of `origin/main`, and `staging.py up`
refuses an image whose revision label is not on `origin/main` (or has none). Test a branch on staging by landing it on main first.
`staging.py reset` refuses an image that is not on `origin/main`, and `up`, `reset` and `check` fail when the applied goose versions differ from the migrations main holds at the running image's commit (unknown or missing versions are named). `reset` also creates `staging_guard.migration_files` (a schema the server never touches) and every apply records each migration file's SHA-256 there; `check` fails when a number's file no longer matches (a branch migration whose number main later reused). If staging's migration table ever disagrees with its objects, rebuild it (`staging.py reset`, zero compatibility: never patch the table).

Staging machines: containers `pb-stg-a` and `pb-stg-b` on database-test-host paired with a `pb` built with that `DefaultServerURL`.
Staging never reads or writes prod data; it copies only the WorkOS client id/key and the Cloudflare DNS token from the
prod env, in memory. `staging.py edge <edge image>` runs a staging edge as a plain container `pb-stg-edge` (no `pbh`, no firewall or nft
change; the prod edge keeps 80/443/7272-7275): it registers the node the way a claim would (SQL, as
`selfhost_tunnel_process_test.go` does), pins the account to a self-hosted-only pool, marks ingress verified by hand
and listens on TCP 18445 (carrier). State on 2026-11-12: node ready and heartbeating, edge set assigned, machine
carriers attached; `pb send` still fails after the file-transfer descriptor (cause not found yet). Limits by design:
preview URLs never carry a port, so previews and tunnels cannot be served from a non-443 edge, and UDP (HTTP/3, QUIC)
is closed on the host. `gated-deploy.py --stage` runs `deploy/staging-canary.sh` (exec both ways + ssh) first. Prior art: Google SRE canarying (stage, then a small prod slice, then all, with automatic rollback).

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

## Edge and relay logs survive restarts

pbh starts the edge and relay containers with Docker's `journald` log driver when the daemon has it and the host runs
journald (else `json-file`, `max-size=50m`, `max-file=5`; a start never fails over logging). Read history from before the
last restart or recreate with `journalctl -t paperboat-edge` (or `-t paperboat-relay`, or `CONTAINER_NAME=<name>`;
`IMAGE_NAME` and `CONTAINER_ID` are fields too) and `--since/--until`; `docker logs` still shows the current container
(Docker 20.10+ dual logging). `~/bin/pb-rehearsal-ro edge-logs` picks the journal automatically. Install/runbook check
on every edge/relay host: the journal must be persistent — `/var/log/journal` exists (with the default `Storage=auto`)
or `Storage=persistent` is set in `/etc/systemd/journald.conf` — else the journal is lost on reboot. Checked 2026-11-30:
eu-1 and anvit have `/var/log/journal` (Docker 29.10.1 and 26.0.2). Containers pick up the driver on their next
pbh start (install/update), not before.

## Server logs are kept for 7 days

The server container is replaced by every rollout, and its json files (compose.yaml: `50m` x 5) held only about three
hours (2026-11-30). `rollout-server.py` therefore starts each server with Docker's `journald` driver
(`tag=paperboat-server`, through the generated `compose.journald.yaml`) when the host was set up (below), the daemon
has the driver and the host keeps a persistent journal; otherwise the json files stay (with a warning when the host was
not set up), and a rollout never fails over logging. Read history, also of
replaced containers, with `journalctl -t paperboat-server --since '-2 days'` (or `CONTAINER_NAME=<name>`); `docker logs`
still works for a container that exists. For a journald container the rollout copies nothing to `rollout-logs/`.

**One-time step on the server host (by hand, as root).** Copy `setup-server-journal.sh`, `compose.yaml` and
`rollout-server.py` from `deploy/` to `/opt/paperboat` and run `sh setup-server-journal.sh`; the running server moves to
journald at the next rollout. The script keeps `paperboat-server` lines out of `/var/log/syslog` (journald forwards to
rsyslog, which would store them twice), then caps the journal (`SystemMaxUse=32G`, `SystemKeepFree=10G`; override with
`SERVER_JOURNAL_MAX_USE_GB` / `SERVER_JOURNAL_KEEP_FREE_GB`) in place of the default 10 % of the disk, at most 4 GB. It
restarts only rsyslog and systemd-journald.

**7 days is the target** (user decision 2026-11-30). Measured 2026-11-30: 137,000 server lines an hour (91 % the per-request `http_request` line),
1,274 bytes each in the journal, so 7 days are about 27 GiB. After the old database dumps were cleared (2026-11-30) the
control-plane host had 48 GB free of 75, so the 32 GB cap fits with about 18 GB left (the 10 GB reserve holds above it). The drop-in also sets `RateLimitIntervalSec=30s`, `RateLimitBurst=100000` so journald does not drop server
bursts. `sh setup-server-journal.sh check` prints the effective journald settings (`systemd-analyze cat-config`), the free
space, the oldest server line, how many days fit now (warns below 7) and journald's `Suppressed` (rate-limited) count.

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
`failure_code`). The server trusts forwarded client addresses only from `trusted_proxy_cidrs`; if the
proxy's Docker network address changes (a new Compose network), update that CIDR (today `172.18.0.0/16` and
`fd7d:5062:6f61::/64`, `compose.yaml` `networks`) and redeploy the server with a changed image label so the container is
actually replaced.

**Changing the network.** `docker compose up` never changes an existing `paperboat_default`: after editing
`networks.default`, disconnect its members (`docker network disconnect`), `docker network rm paperboat_default`, `up -d`
the Compose services, reconnect the server, canary and other containers, then redeploy the server as above.

## Shared endpoint engine: rehearsal plan and chaos-test spec (PLAN.md 3a; no code yet)

**Migration rehearsal (every migration of the series).** Run `paperboat-backup` on the database host; restore the newest dump into a new
database in the isolated test PostgreSQL (`pg_restore --no-owner --no-privileges`); run `db.Migrate` against it and assert:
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
rate_limited, shaping_exhausted, invalid_lease, service), read the same way.
