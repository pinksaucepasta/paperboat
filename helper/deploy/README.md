# Install a self-hosted node

Ubuntu 22.04/24.04/26.04 or Debian 12/13 on amd64/arm64, systemd and public inbound connectivity are required. There
is one way to add a node: the install command.

```sh
# A node: copy this command, with its token, from the console (Network, your region, Add node) or, for everyone on a Paperboat,
# from its admin panel (Regions, the region, Add node):
curl -fsSL https://get.pprbt.dev/selfhost | PAPERBOAT_JOIN=<token> sh -s -- --api <server>
# A Paperboat of your own: asks what to set up. On a machine that has a node it upgrades the node:
curl -fsSL https://get.pprbt.dev/selfhost | sh
```

The installer is one fixed script. It takes the version GitHub marks Latest (a release that only our own servers try never is), the `selfhost-<version>` release of it, downloads the package
for this CPU with the release's `SHA256SUMS` and `SHA256SUMS.sig`, verifies the signature with the release key
embedded in the script (installing `ssh-keygen` from OpenSSH through the system package manager when it is missing;
it never skips verification), checks the package SHA256, installs `pbh`, installs Docker Engine from Docker's official apt repository (its signing key pinned to Docker's published fingerprint, no script run) when Docker is missing or leaves an installed Docker 20.10 or newer alone, pulls
the selected relay/edge images (an unreachable registry or wrong architecture stops the
install before anything changes) and enables a protected system service. The helper runs
the images with host networking and a protected state mount; runtime binaries are not
installed on the host. Re-running the same command upgrades in place and keeps data.
Official packages know the public-address endpoint of the deployment they were built for,
so the host's public IP is detected automatically. Pass `--endpoint-host` (the public IP)
to override it, for example behind NAT or on a multi-homed host. No domain is
required to install or claim. Public browser and runtime routes require customer-owned
domain configuration in the dashboard before publication; do not use a Paperboat-managed
domain for a self-hosted route.

The install command carries `--api` and a join token (in the environment, so no other user of the server can read it): the token is for one server
and one hour, only its hash is kept on the server, the installer hands it to pbh in an owner-only file, and pbh neither
stores nor prints it. pbh asks where the server goes before it installs anything, and once its claim listener runs it
sends its address and claim code; the control plane then claims it there. It keeps trying for ten minutes while TCP 7277 is closed.
Both roles are installed. Which of them runs is chosen in the console or the admin panel; pbh reads it at its check-in every minute and
starts or stops the containers.

A node for everyone also gets its DNS name and the domains it serves with the command, and it is added only once every port it needs
answers from outside: the admin panel shows which one is closed. The bootstrap TLS key is pinned by the claim code, which pbh
sends with its address and never prints; ownership is assigned only by the authenticated control-plane claim.

Tunnel edge ownership is exclusive per workspace: choose managed-only or
self-hosted-only. There is no mixed tunnel pool or managed fallback. A workspace
may select up to 32 enrolled tunnel installations; Paperboat chooses at most two
ready selected edges for a tunnel publication and one for a temporary tunnel. Relay pools
remain Personal-scoped and retain mixed or self-hosted-only modes.

Set each self-hosted hostname's A/AAAA records to exactly the verified public
ingress addresses Paperboat selects for that publication. After changing a pool
or placement, explicitly verify DNS again in the dashboard (or run
`pb domain verify <domain>`) and wait for the
certificate to become ready. Stop active tunnels in that workspace
before switching between managed-only and self-hosted-only; the control plane
rejects a live mode change.

Configure customer DNS and certificates before restarting or recreating those
publications.

A self-hosted node needs no certificate: browser terminals are served by Paperboat's managed edges, and the
control plane verifies your node's endpoint hostname against the identity it enrolled with. Just point the
hostname at the server and keep ports 80 and 443 open (`pbh doctor` checks the host).

Default inbound ports:

| Components | TCP | UDP |
| --- | --- | --- |
| Claim API (all installations) | 7277 | — |
| Relay only | 443 | 443 (STUN), 7275 (QUIC) |
| Tunnel only | 80, 443, 7272, 10000-59999 | 443 (HTTP/3), 7273, 10000-59999 |
| Both | 80, 443, 7272, 7274, 10000-59999 | 443 (HTTP/3), 7273, 7274 (STUN), 7275, 10000-59999 |

`pbh install` opens the ports the installed components listen on in the host firewall itself (ufw,
firewalld, iptables or nftables; TCP and UDP as the table shows, the claim port from `--claim-listen`
included, and the public tunnel range 10000-59999, TCP and UDP, on a tunnel installation) and records the rules for `pbh uninstall`; the service re-adds iptables and nftables rules on
every start. The claim port stays open: pbh keeps the claim listener running, and the same code is
accepted again when the control plane retries a trust rotation. The cloud network rules (security group,
security list) are yours to set; the install prints them. TCP 443
alone permits HTTP/1 and HTTP/2 but leaves HTTP/3 unreachable; verify UDP 443
from outside the host. On hosts behind public-IP NAT, scope host firewall rules
to the configured local gateway bind address.

Flood protection on a tunnel installation: `pbh install` loads the nftables table
`inet paperboat_edge_guard` (rules in the state directory, `edge-guard.nft`) and
the service re-loads it on every start. It drops a source opening more than 100
connections a second (burst 200) and resets a source holding more than 512 (4096 beside a self-hosted server, where a whole
office has one address), on
TCP/UDP 443, 7272-7275 and the public TCP range (the edge itself limits public UDP); IPv6 sources count per /64. Only traffic
arriving on an interface with a default route counts; loopback, container and VM
bridges and VPN interfaces are never limited. A host without `nft` installs
without it and `pbh doctor` names it. The edge process adds
per-address limits of its own (20 TLS handshakes/s, 100 requests/s burst 3000,
256 in flight, 20 new WebSockets/s) and caps one name at a quarter of its TLS
slots. Volumetric attacks are your hosting provider's to absorb; if your host
is a target, put the fallback edge of the pair at a different provider.

A connected process is not readiness. Dashboard node status reports actual
control-plane registration, health, and tunnel ingress verification. The service
starts component runtimes after durable claim configuration and retries runtime
crashes (the systemd unit runs `pbh serve`; `pbh help` lists every command). `pbh status` shows service status. `pbh uninstall` stops the service,
removes its owned containers, its host firewall rules (found by their `paperboat-edge`
comment on iptables and nftables) and its helper
executables, and retains protected local
identity, credentials and configuration for reinstall. To permanently delete that
data, explicitly run `pbh uninstall --remove-data`. Remove
the node in Network to revoke its registry entry. Docker and unrelated containers
are retained.

Every release tag publishes the server, relay and edge images and then the signed
`selfhost-<tag>` release (the service-containers, service-containers-public and selfhost-release jobs of release.yml;
they run after the release is published). The relay and edge GHCR packages must be public:
the image job fails when an anonymous pull does not work.
The `selfhost-release` job sets `PAPERBOAT_SELFHOST_ADDRESS_URL` to the API server's
`/selfhost/address` (`PAPERBOAT_DEFAULT_SERVER_URL`; the release host is behind a CDN and
cannot see the caller's address) before packaging. The helper binary embeds that
initial endpoint, so the installer preserves automatic public-address detection
without a domain literal in source. Runtime configuration can override it.
Build one required artifact with
`helper/deploy/package-selfhost.sh VERSION amd64 ABSOLUTE_IGNORED_BUILD_DIRECTORY`.
It builds only a clean checkout (no uncommitted or untracked files) of a commit on
`origin/main` (`deploy/main_commit.py`, which fetches main, so the clone needs its
full history); `pbh version` prints that commit as `(revision <sha>)`.
The release publisher must render `install.sh` with the configured immutable
architecture-specific `PACKAGE_URL_AMD64`, `PACKAGE_SHA256_AMD64`,
`PACKAGE_URL_ARM64`, and `PACKAGE_SHA256_ARM64` values. An unconfigured endpoint must
not claim an installation is available. Packages include Paperboat and upstream
Tailscale license notices.

Relay payloads remain end-to-end encrypted between endpoints. Public/browser HTTP
terminates TLS at the tunnel edge: its machine administrator can inspect plaintext
and connection metadata there. TLS pass-through preserves origin TLS and opaque
payloads but exposes SNI and connection metadata. Infrastructure TLS pins never
replace the certificates selected for published browser domains.

Keep encrypted backups of `/var/lib/paperboat-selfhost`; it contains the persistent
installation TLS key, single-use-code verifier, scope assignment, component runtime
credentials, and tunnel usage-signing key. Never start two machines from one backup.
The helper preserves identity and ownership on reinstall with the same settings.
Claim/carrier infrastructure certificates carry one-year validity. The helper
checks at startup and every six hours, renews within thirty days of expiry using the same
protected key, and restarts its runtime components to reload the replacement.
Failed renewal preparation leaves the previous certificate untouched and schedules
a retry. Runtime JWKS is loaded at
startup; issuer-key updates also require a controlled service restart. Existing
streams close on restart and are not replayed by the data-plane node.

`package-selfhost.sh` builds `SENTRY_DSN` into `pbh` (the release's; empty in any other build). `pbh` reports its own errors there
with the environment `self-hosted` and a random installation number, unless the settings file `/etc/paperboat/paperboat.env`
says `PAPERBOAT_TELEMETRY=off` or names `PAPERBOAT_SENTRY_DSN` (`pbh` reads no setting from its environment). The relay and edge
containers get `PAPERBOAT_SENTRY_ENABLED=false`, because their images carry our DSN; they
report when the installation holds an owner-only (mode 0600, at most 4 KiB) file
`/var/lib/paperboat-selfhost/sentry-dsn` with the DSN. `pbh apply`, `pbh install` and updates write `PAPERBOAT_SENTRY_DSN` of the
settings file there. Without that line `pbh apply` takes the file away, except on a node that was added with an install command: there
what `pbh install --sentry-dsn` or a deploy stored stays. When it starts a container `pbh` passes
`PAPERBOAT_SENTRY_ENABLED=true` and `PAPERBOAT_SENTRY_DSN_FILE=<that path>` (the path, never the
DSN, so it is not in the process list or `docker inspect`). The release is the image's own
(`paperboat-relay:<version>` / `paperboat-edge:<version>`, baked in by the image build). On a Paperboat-managed
(`global`) node with that file `pbh` also passes `PAPERBOAT_REPORTING_REQUIRED=1`: when the DSN is not usable the container serves as before
but its private `/readyz` reports `reporting_unconfigured` (`deploy/README.md`). Self-hosted nodes never get it;
`PAPERBOAT_REPORTING_REQUIRED=0` in the settings file turns it off for a global node. Another DSN
replaces the running containers with the next `pbh apply` or `pbh install`. Runtime
reporting excludes
private traffic, credential values, headers, URLs, raw errors, locals, and command
arguments; public browser traffic still has the edge trust boundary described above.

The signed package carries `images.json`: every container image of the release with its sha256 digest
(`PAPERBOAT_SELFHOST_IMAGES` at the package build; release.yml takes the digests from the run that pushed the images).
`pbh` keeps it beside its binary and runs exactly those images; a list of another release, or an image named only by its
tag, is refused before anything changes. An operator can name another image with `--relay-image`, `--edge-image`,
`--server-image` or `--proxy-image`, always by its content: `NAME@sha256:…`, or the ID (`sha256:…`) of an image that is only
on that machine. The initial public-address API uses `PAPERBOAT_SELFHOST_ADDRESS_URL`.
Image configuration is atomic and owner-only; the claim and certificate identity
remain owned by the shared installation supervisor.

After a claim, the launcher waits for the exact runtime credential's node to
report a new process epoch and a fresh ready heartbeat at
`GET /v1/selfhost/runtime-readiness`. A running container alone is insufficient.
Shutdown drains and removes only containers labelled for that installation and
keeps its protected state. A foreign container with a colliding name is refused.
No Docker daemon network configuration is changed when Docker is already present.

The install command sets the region. Users see the region, not the server: servers enrolled with the same region
back each other up, spread load, and let a machine be replaced without downtime.
Re-run the installer to upgrade images. Existing roles, ports, domains,
region, name, TLS paths, claim and private identity are read from the protected
installation; they do not need to be repeated. Conflicting settings flags are
refused before the upgrade. Externally managed trust and certificate files are
mounted at their original absolute paths with read-only access.

For a claimed node, installation succeeds only after every owned container has a
new process epoch and a fresh authenticated ready heartbeat. A failed image
startup restores the previous image configuration and restarts it; the package
installer also restores its previous helper and unit on failure. Data is retained
for recovery. Successful Docker migration removes the retired host runtime
executables. The initial unclaimed installation verifies its pinned claim TLS
listener; runtimes start after authenticated enrollment.
