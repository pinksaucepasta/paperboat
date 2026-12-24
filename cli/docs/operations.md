# CLI Security And Operations

The CLI sends `X-Paperboat-Client: paperboat` and
`X-Paperboat-Protocol: 1` on control-plane requests. Release builds also send a
versioned `User-Agent`. Unsupported protocols must be rejected with HTTP 426 or
`incompatible_client_version`; `pb` reports the upgrade message and does not
retry.

- Never put machine, access, or refresh tokens in URLs or logs.
- A rejected session requires signing in again with `pb login` (or the enrollment command from the dashboard); there is no local-shell fallback.
- Upload failures are fail-open only for the affected paste. Image bytes and paths are never logged.
- For a stolen machine, revoke its client session in the dashboard, then run `pb auth logout`.
- A machine revoked with `pb machine revoke <machine>` or in the dashboard loses access at once.
  On that machine a command fails with "Your Paperboat session is no longer valid. Run `pb login`
  ...", `pb status` reports that Paperboat is signed out on this computer and to run `pb login`,
  and `pb doctor` reports "This computer is signed out of Paperboat: its sign-in was revoked".
  The machine stops retrying (credential refresh and private-access polling back off, then stop at
  that signed-out state) instead of looping; run `pb login` to add it again.
- During outages, use `pb doctor`; never bypass the common Paperboat transport or expose a raw
  machine port. `pb ssh` is allowed only when its stream succeeds through the normal selected
  direct/relay/WSS carrier and terminates at the machine's system `sshd`.

Account refresh uses the same v1 endpoint for browser-login and installation-bootstrap
sessions. Before rotating, the CLI stores a random 32-byte attempt ID as 64 lowercase
hexadecimal characters and retains the original refresh bearer in the credential store
under its shared profile lock. Transport interruption or a partial credential save resumes
that exact attempt on the next run. The server returns the original encrypted recovery
receipt without extending expiry; using a different attempt with a rotated bearer still
revokes the session family. Once both credentials and profile metadata are committed, the
CLI removes the pending receipt. If the recovered access lifetime is zero, it commits the
successor refresh token and rotates normally before making an authenticated request.
Keep credentials in the configured credential store; do not remove pending refresh state
to work around a failed request. Revoked or expired sessions require normal `pb login`.

Production connection metrics are written as validated JSONL to
`diagnostics.event_log_path`, or `telemetry.jsonl` beside the CLI config by
default. The file is restricted to mode `0600` and never contains network endpoints,
candidate addresses, credentials, private-content bytes, or local/machine paths. Opaque endpoint
IDs may appear only where the documented diagnostic contract requires them. Its configured size
limit bounds disk usage; the oldest accumulated events are truncated when the
next record would exceed that limit.

Terminal output compression is application framing shared by QUIC and WSS. Terminal
sequence, replay, queue, and PTY byte counters describe decoded user bytes; connector
and edge wire counters describe encoded bytes and therefore need not match. Repeated
terminal codec failures indicate an incompatible or corrupt peer: stop reconnecting,
retain only typed diagnostics and counters, and upgrade both runtime endpoints. Never
capture a terminal payload for diagnosis.

Each ended or replaced client transport connection records metadata-only
`terminal.compression` events for raw/Zstandard frame counts, decoded and encoded bytes,
decode nanoseconds, and typed failure count. These events intentionally omit project,
environment, session, request, and user identifiers and never include payload bytes.

The client output queue is bounded by 256 complete decoded events. Each event is bounded
by `MaxTerminalOutputBytes`, so its worst-case decoded admission is
`helperOutputQueueDecodedLimit` (about 64 MiB) regardless of encoded size. Output received
before attach completion is separately bounded to 64 events, 1 MiB encoded, and 1 MiB
decoded before any payload is queued.

Threat-model sign-off, cross-service metrics and audit events, artifact signing,
SBOM/provenance, and revocation propagation evidence remain release work in the
owning repositories.

Pushing a validated `YYYY.MM.DD.X` tag runs `.github/workflows/release.yml`. It builds the
five native assets (Linux amd64 and arm64, macOS arm64, Windows amd64 and arm64), verifies their
GitHub API-reported size and digest, signs the five TUF asset targets, and atomically publishes the installer and
TUF metadata. The Android app is the release asset `app-release.apk`, signed with Paperboat's Android key and listed in
`SHA256SUMS`. The
server publishes metadata only; installers and runtime updates download executable bytes from
the immutable GitHub release URLs recorded in the signed metadata.

General incident procedures are maintained in [runbooks.md](runbooks.md).
The complete v1 tunnel workflow is in
[tunnels.md](tunnels.md), with focused recovery procedures in
[runbooks-tunnels.md](runbooks-tunnels.md).

When encrypted ENV delivery is not ready, native exec returns the established
`environment_unavailable` code through the local API and an instruction to wait
for ENV delivery to apply. Remote error text and private ENV data are not forwarded.

Native exec and SSH peer requests carry the canonical selected `workspace` through
`paperboat.peer-stream-request/v1` to daemon descriptor issuance. Personal launches
explicitly use `personal`; Team launches retain the exact team slug on retry.
The daemon validates selector syntax, and the control plane authorizes the selected
workspace and exact resource before issuing execution credentials. Connections with
an existing browser or shared-session credential retain that credential's resource
and workspace authority; a local selector cannot replace it.

## Machine runtime services

`make build` builds the single `bin/pb` executable. For a foreground development
run, use `bin/pb daemon --config /absolute/path/to/config.json`; another terminal
can use `bin/pb status --json`. SIGTERM drains local requests and closes the daemon's
transport leases before releasing its process lock. A crash leaves a stale socket;
the next daemon may remove it only after acquiring the exclusive owner lock.
Service-owned host, config and update roles run beneath `pb daemon`; `paperboatd`
is the logical service name. Platform package/layout qualification and packaged update
recovery remain the following migration gates.

`pb status` and `pb wait` use the machine's one local daemon. It is a system service
(`paperboatd.service` on Linux, the `paperboatd` LaunchDaemon on macOS, a
LocalSystem service on Windows); on Linux and macOS it runs as the operator, the account that installed
`pb`. When its owner-only Unix socket is already healthy, commands only read the local API. If the socket
is absent or refusing connections, the CLI makes one attempt to start the service, then waits
up to 30 seconds for a validated snapshot. Permission, protocol-version, and invalid-state
failures never trigger service replacement. The service resolves the installed executable itself
and runs it with `daemon`, preserves an explicit config/server selection, uses the
system state and runtime paths, and holds the process lock that authorizes stale-socket
cleanup. `pb uninstall` stops and unloads this service before removing its definition or
state.

Active peer clients publish metadata-only `paperboat.transport-observation/v1` records to
the owner-only local API. Records contain a random process source ID, monotonic sequence,
machine ID, selected path category, standby path, the signed descriptor's relay region for
relay-backed paths, active lease count, coarse network-condition categories (NAT mapping,
captive portal, path MTU, router protocol and mapping, mapping lifetime), and a maximum
30-second expiry; they never contain relay URLs,
endpoints, candidates, network fingerprints, credentials, or payloads.
The daemon rejects stale or replayed records, caps publishers and consumer counts,
aggregates concurrent processes, and expires crashed publishers. Closing a peer connection
publishes an immediate zero-consumer record. Control-plane inventory refreshes preserve
this local overlay, while the snapshot store alone assigns monotonic status generations.

For online current installations, the same bounded inventory refresh reads the
generation-fenced managed SSH target and active host-key set. A missing target reports SSH
as unavailable, a target without approved current-generation host keys reports degraded,
and only matching current generations plus healthy local managed-SSH integration report
ready. Authentication, authorization, and
malformed authority fail the refresh and preserve the last good snapshot rather than
guessing readiness.

Machine SSH names use the server-owned `alias` field, not display names. Aliases are
lowercase ASCII DNS labels and unique within an account while the machine is active.
Enrollment derives a stable label, avoids reserved Paperboat command and infrastructure
names, and allocates deterministic `-2`, `-3`, and later suffixes under account-scoped
transaction serialization. Local inventory rejects absent or malformed aliases.

Managed SSH uses the canonical OpenSSH host `<machine>.<local access domain>` (the local access
domain is the one your Paperboat server publishes, `ppr.boats` on the hosted service; `pb config local-access show` prints it).
A workspace's own private domain is a second name for the same machine: the configuration lists each machine under it by name and
has no rule for the whole domain, so other hosts of the domain stay yours. SSH aliases are
handled by the installed Paperboat `ProxyCommand`; they do not depend on local DNS or the
browser gateway. `pb ssh <machine>` delegates to the system OpenSSH client as
`<setup-user>@<machine>.<local access domain>`, where the setup user is the operating-system account that
ran `pb setup`. That registered user is an authorization boundary: an explicit username
is accepted only when it exactly matches the registered target, and any other username
fails before the SSH stream opens. The installed `Host *.<local access domain>` configuration uses the
same ProxyCommand, public selector for the credential-store-backed managed identity, and
strict host-key source for native `ssh`, `scp`, `sftp`, `rsync`, Git-over-SSH, and OpenSSH
forwarding. Native ecosystem commands should spell the registered user explicitly, for
example `scp file root@hn.<local access domain>:/tmp/file`.

A machine trusts only the managed-SSH CA set the server signed for it (keys, principal and revoked certificate key
IDs in one token, verified against the server's JWKS) and refuses an older one than it applied. On Windows the
service trusts only sets signed for one owner account, pinned under its administrator-only state; sets for another
account write nothing. The elevated `pb pair` shows the email and id of the account its install command adds the
machine to on its server, which must be the build's own or the installed one (`--yes --account <id>` for
scripts counts only when pb is started from an elevated terminal, never through a UAC prompt; it trusts whatever
elevated process started pb: an elevated shell the administrator opened, or, with UAC or Admin Approval Mode off, any
process, since everything is elevated then), recipe pairing prints the recipe session's account, and `pb login`
pins the account it signed in as (the service checks the session with the server itself). Trust is per OS user, the
same model as Tailscale: a process of the computer's recorded login user can sign in and re-pin; another OS user
cannot. Until then `pb ssh` to that machine says to run `pb login` there; `pb reset` keeps the account, and
`pb set --user` or uninstall removes it. A host child that stops sending sets freezes the CA set it last wrote on that
machine (an attacker must already run code as the login user); a revoked certificate still ends at its own short
expiry.

### Native editor remoting

Native editors use the installed managed OpenSSH configuration. They must invoke the
system `ssh` client against the canonical host, not replace it with `pb ssh`: editor
backends need OpenSSH's normal command, dynamic-forwarding, file-operation, and reconnect
behavior. The daemon owns the `~/.ssh/paperboat_config` include, the per-machine
`<alias>.<local access domain>` target block, the Paperboat `ProxyCommand`, the managed identity agent,
and the generation-bound `KnownHostsCommand`.

The setup flow is:

1. Complete `pb setup`/`pb pair` and wait for the machine's runtime and SSH readiness.
   `pb machine list --json` exposes the server-owned alias; do not substitute the
   display name. `pb ssh doctor <machine>` checks OpenSSH parsing, the managed agent,
   current host-key authority, and the native SSH path.
2. In the editor's native SSH or remote-development connection flow, select
   `<registered-os-user>@<alias>.<local access domain>`. Keep the editor on its normal system OpenSSH
   executable so it reads the Paperboat include and preserves OpenSSH forwarding.
3. Allow the editor to start its remote backend in a task-owned workspace. Verify a
   file create/edit/save/reopen, one editor port-forward, and a reconnect after the
   Paperboat connection is interrupted. Independently verify the saved remote bytes.
4. If the editor reports a host-key change, authorization failure, or SSH readiness
   error, stop and run `pb ssh doctor`; never enable `StrictHostKeyChecking=no`, replace
   `KnownHostsCommand`, copy the managed private key, or expose the machine's SSH port.

`pb ssh doctor` checks prerequisites. The acceptance suite below verifies the SSH
operations used by VS Code Remote-SSH directly through the native adapter. This establishes
the SSH compatibility boundary; it is not a claim that every editor lifecycle or deployed
account workflow has been qualified.

Remote-SSH 0.128.0's installed `package.json` and `out/extension.js` were inspected alongside
Microsoft's [Remote-SSH documentation](https://code.visualstudio.com/docs/remote/ssh) and
[troubleshooting guidance](https://code.visualstudio.com/docs/remote/troubleshooting).
Its default Linux path uses system SSH, disables PTY allocation (`-T`), feeds a shell
bootstrap through stdin and enables dynamic forwarding (`-D`). Local server downloads
can be copied with SCP. Optional socket mode uses `-L`; optional PTY allocation uses
ordinary SSH PTY support. `useExecServer` changes the remote backend/bootstrap, not the
underlying SSH operations. File editing runs in the remote backend over the forwarded
connection; it does not require an additional Paperboat file protocol.

| SSH requirement | Native-adapter evidence |
| --- | --- |
| Host selection, user/port, authentication and host-key enforcement | Managed config parse tests; real OpenSSH authentication, wrong-host-key rejection and revoked-access rejection. |
| Non-PTY bootstrap and command streams | Piped shell script, quoted path with spaces, detached backend process, binary stdin/stdout including EOF, separate stderr and exact remote exit status. |
| TCP forwarding | `-T -D … host sh` with a live bootstrap channel and four concurrent binary SOCKS channels; existing local TCP `-L` check. |
| File transfer | Existing real SCP upload and SFTP download with exact saved bytes. |
| Disconnect and fresh connection | Closing the native session terminates the SSH process; new SSH/SOCKS channels work, and the detached backend survives. |
| Optional Unix-socket forwarding and PTY | Real `-L` forwarding to a Unix socket with concurrent channels; explicit PTY allocation. |

Run the focused operation suite with `go test ./internal/peertransport/native -run
'^TestSystemOpenSSHOverNativeTailnet$' -count=1 -timeout=60s`; its `-race` run uses
`-timeout=90s`. The checks use real OpenSSH/sshd and authenticated native streams with
generated fixture identities. Production enrollment, managed-agent integration and
the generation-bound `KnownHostsCommand` are not covered by this suite.

| Editor/client | Intended first qualification | Status | Limitation |
| --- | --- | --- | --- |
| VS Code Desktop + Remote-SSH | Linux client/backend | SSH operations verified | VS Code 1.136.1 / Remote-SSH 0.128.0 also started a backend, saved/reopened a file and forwarded a port through the native fixture on retired Linux test VM amd64. The automation exited after forced disconnection; full editor reconnect is unverified. |
| JetBrains Gateway | Linux amd64 client to an approved Linux machine | Unqualified | Gateway's OpenSSH-config, host-key, backend, and reconnect behavior has not been measured. |
| Zed | Linux amd64 client to an approved Linux machine | Unqualified | No Zed client was available for the required end-to-end scenario. |
| Cursor | Linux amd64 client to an approved Linux machine | Unqualified | No Cursor client was available; VS Code compatibility cannot be inferred. |

The operation suite ran in the Linux arm64 workspace; the partial desktop scenario ran
with client and backend on retired Linux test VM amd64 under Xvfb. It does not establish a separate
linux-test-to-retired Linux test VM network scenario. Windows amd64 and macOS arm64 editor combinations remain
unqualified. Compatibility with the verified SSH operations is expected; universal
native-editor compatibility and full editor recovery are not claimed.

`pb config set route next` stores a rollout route; `pb config set route default` clears it. Every request pb and
its daemon send through Paperboat's HTTP transport (API calls, long polls, the updater's TUF fetches) then carries
`Paperboat-Route: next`, so the server's front door can answer from the new server version during a rollout.
The route lives in the login user's config file (read per request by pb and the host child: no restart) and,
because the service never reads the login user's files, also in `root/route` (the command tells it with the
`set-route` admin operation, and fails with the reason when the service cannot be reached). `pb status` shows the
route when one is set. A root pb process (install, update, the service) reads `root/route`, never the login user's
config. `PAPERBOAT_ROUTE` overrides it for one process (a command, not the service). A name is
lowercase letters, digits and dashes (at most 32, starting with a letter); anything else fails the request and
says where to fix it. Only the default config file counts: `--config` elsewhere changes where `pb config set route`
writes, not what any process reads. It is not pb's update channel and carries no account data.

An administrator may set `PAPERBOAT_HTTP_PROXY`, `PAPERBOAT_HTTPS_PROXY`, and
`PAPERBOAT_NO_PROXY` as proxy policy on the Paperboat service itself: on Linux as `KEY=value`
lines in `/etc/default/paperboatd` (root's file, read by the unit's `EnvironmentFile`; restart
with `sudo systemctl restart paperboatd`), in a container with `docker run -e`. paperboatd refuses
to start when that file can be changed by another account, or sets `PATH`, a dynamic loader
variable (`LD_*`, `DYLD_*`) or another variable that would act on root itself; the refusal names
the variable. paperboatd passes exactly these, the standard `HTTP_PROXY`, `HTTPS_PROXY`,
`NO_PROXY` (and lowercase forms), `PAPERBOAT_CONTROL_CA_FILE`, `PAPERBOAT_CONTROL_ISSUER` and
`PAPERBOAT_CONFIG_REPOSITORY_HOSTS` from its own environment to the processes it starts as
the login user; nothing is taken from the login user's environment, and an unset value is
not passed. On macOS the native system proxy settings apply. These settings take precedence over the
standard process environment and native macOS and Windows (WinINET, WinHTTP) proxy settings for all runtime-owned
control, WebSocket, update, artifact, and configuration traffic. Proxy URLs must use
`http` or `https`, contain a host, and contain no credentials, path, query, or fragment;
invalid policy prevents the runtime from starting. On macOS and Windows, Paperboat asks the
operating system to evaluate the system PAC script (CFNetwork on macOS, WinHTTP on Windows);
on macOS it downloads the script itself, directly and without a proxy, up to 1 MiB. Linux uses
the environment variables only. Paperboat never accepts proxy credentials in configuration. For
private temporary tunnel hostnames and a selected exit node, hostd sets one local PAC as this OS user's
system proxy (GNOME settings, Windows Internet Settings, macOS network services). A PAC or proxy
you or your company set is never replaced; web browsing then does not use them, and
`pb exit status` and `pb doctor` say so. The previous setting is journaled first and put back when
the service stops, at the next start after a crash, and on uninstall.

`pb exit use <machine>` covers web browsing and apps that use the system proxy. Every other app
keeps your own network; one that supports a SOCKS5 proxy can use the address `pb exit status`
prints (`curl -x socks5h://127.0.0.1:<port> <url>`, `git -c http.proxy=socks5h://127.0.0.1:<port>
clone <url>`). With `socks5h` the exit machine resolves the name. The local proxy serves only the
OS user it runs as and asks for no password. While the exit machine is offline or no longer
offered to you, requests to it are blocked, not sent directly, until `pb exit off`.

When a firewall inspects TLS (a company CA re-signs HTTPS) or blocks UDP, connections to machines
fall back to an HTTPS tunnel (WebSocket over HTTPS, port 443) to the Paperboat node. The tunnel
is verified with the system trust store and goes through the company proxy when there is one;
inside it pb runs its own mutually authenticated, pinned TLS 1.3 unchanged, so no exclusion of
`*.pprbt.dev` from inspection is needed. pb logs `TLS inspection detected; using the HTTPS tunnel`
when it switches. The daemon, carrier and host services use the company proxy for the control
plane too.

`pb pair` installs the terminal host and its `runtime` connector. Configuration sync is a
separate `__runtime-config` service and starts only while the local machine has an
assignment. Neither process initializes temporary tunnel monitoring.

`pb tunnel <port|url|path>` creates one tunnel with a lease, which the stable host
runtime finds in its tunnel list and serves. The host runtime owns the machine-wide authenticated carrier, origin
probe, owner-session heartbeat, recovery, and cleanup. CLI processes observe the lease and
never create competing carriers or per-tunnel operating-system services.

`--background` transfers owner lifetime to the daemon only after readiness; without `--ttl`
it runs until stopped or the computer restarts (`--ttl` cannot exceed 24 hours); a reboot
always releases it. Tunnels are the permanent feature.
`pb tunnel list` and `show` read canonical server resources. `pb tunnel delete` revokes the
lease and converges the route, carrier registration, and owner session. `--domain` attaches
a verified custom domain. `--private` uses the hostd-owned narrow local proxy/PAC route so
browser traffic carries no Paperboat credential or browser login state.

`pb tunnel doctor --bundle /absolute/output.zip` previews a bounded, redacted host-runtime
support bundle without returning source paths or secrets. Add `--write-bundle` to publish
the previewed file. Machine capability changes, machine revocation, and uninstall revoke runtime authority
and retire affected temporary tunnel routes.

Machine-control credentials renew in memory and are bound to the enrolled Ed25519 key and
installation generation. Reinstall or machine revocation invalidates them. Never
copy a runtime state directory to another machine.

## Containers (`pb daemon --foreground`)

Any Linux container can run Paperboat without systemd. `pb daemon --foreground` is the
container's main command, like `tailscaled`: one supervisor that checks the state tree, enrolls
the machine on its first start and runs `hostd` (which owns terminals, managed SSH, file
transfers, tunnels) as the user that started it: root in a stock container, uid N
with `--user N`. There is no separate service account. It runs what the installed service runs:
the host child (`pb daemon __host`, with hostd) and the sessions process (`pb daemon __sessions`,
which owns the terminal PTYs) as its children. It never installs or changes a service; `SIGTERM`
drains hostd, stops the sessions process and exits 0, and hostd ending by itself exits with its
status.

```sh
curl -fsSL <installer URL> | sh          # on a machine without systemd: installs pb, changes nothing else
PAPERBOAT_ENROLLMENT_CREDENTIAL=<token from pb machine add> pb daemon --foreground
```

The token is needed on the first start only. The machine keeps its enrollment under the service
user's `$XDG_STATE_HOME` (default `~/.local/state`; `/state` in the supplied image), so a restart with the state volume attached needs no token and no machine
ID (`PAPERBOAT_MACHINE_ID` is optional and, when set, must match). The control server defaults
to the build's, like a normal install (`PAPERBOAT_CONTROL_URL` overrides it, https only). Keep
that state persistent and attached only to this container, and run
with an init process (`docker run --init`) so orphaned processes are reaped. Without systemd,
`pb install` copies the binary (`/usr/local/bin/pb` as root), and `pb pair` or `pb login` enroll the
machine and start the user's daemon and this supervisor detached. Run `pb` inside as the service user:
`docker exec <container> pb send ...` in a stock (root) container, `docker exec -u N <container> pb ...`
with `--user N`. A container without root has the same features, with [these differences](../deploy/container/README.md#containers-without-root).

There is no in-container updater: a new version is a new image or binary and a container
restart, which is supervisor-class maintenance. A start with a new `pb` retires the replaced
version's session owner records and pinned copy; terminal history stays readable. Use the supplied
[container deployment guide](../deploy/container/README.md) and Compose definitions; they make the
root filesystem read-only and publish no host port.

### Native operational telemetry

Official native releases report by default using release-injected DSN/release values;
`PB_SENTRY_ENABLED=false` disables export. Ordinary source builds have no destination
and require `PB_SENTRY_ENABLED=true`, their own HTTPS `PB_SENTRY_DSN`, and
`PB_SENTRY_RELEASE`. Explicit destination/release settings override build defaults.
These defaults are not an attestation mechanism: client reports remain untrusted.
When enabled, safe operational logs and
metrics default on; `PB_SENTRY_LOGS_ENABLED=false` and
`PB_SENTRY_METRICS_ENABLED=false` independently disable them.
`PB_SENTRY_TRACES_SAMPLE_RATE` defaults to `0`: pb sends no transactions. Set it above `0` on
one machine under investigation (not fleet-wide: see support-references.md, "Trace sampling"). Values must be
finite numbers from zero through one.
Routine daemon polls and other control requests export their success logs and traces
1 in `PB_SENTRY_SUCCESS_SAMPLE_EVERY` (default `10`; `1` exports all; a whole number
of at least 1). The first success after a failure, every failed, rejected or canceled
request, exceptions and faults are always exported, and operation counts stay complete.
Interactive commands are not sampled.
`PB_SENTRY_ENVIRONMENT` defaults to `production`. Boolean overrides accept only
`true` or `false`; malformed signal configuration disables the exporter.

The command boundary records fixed command families and success, failure,
rejection or cancellation. The owned control API client records request outcomes
and sampled child spans without URL paths, arguments, bodies or headers. It sends
`sentry-trace` only to its configured Paperboat server origin and never sends
baggage; uploads to other origins receive neither. Runtime lifecycle events export
approved lifecycle stages (`component_start`, `component_shutdown`,
`component_rollback`), fixed failure/cancel/deadline codes, health dimensions and
outcomes. Stable daemon startup, failed-start cleanup, retry recovery and shutdown
export directly at their owning lifecycle boundary even when no EventLog is
configured; component names use a fixed allowlist. Diagnostic records export only a fixed
operational category and severity-derived outcome. Failure capture includes a
sanitized stack and support reference. Runtime events outside an active request
use the process support reference, rather than inventing distributed parentage.

The built-in native metric registry is sampled every 30 seconds and on shutdown.
Gauges keep their names; cumulative counters become `<name>_snapshot` gauges;
histograms export `<name>_sum_snapshot` and `<name>_count_snapshot`. Fixed registry
labels use `dimension.<label>`. Custom metric schemas and histogram buckets remain
local. These snapshots preserve cumulative evidence across missed deliveries.
`paperboat.operation.count` and `paperboat.operation.duration` provide bounded
operation samples; duration is in seconds. References and trace IDs are excluded
from metric dimensions.

Each process limits operational logs to 120/minute, operation metric items
to 32/minute, trace starts to 120/minute, and errors to 3/minute. Registry sampling
has its own budget per flush (one SDK metric batch): 64 rotating series plus the four
diagnostic health gauges, independent of the operation budget. Between 15-minute full
refreshes only series whose value changed are sent. At most four registries and 8,192
candidate samples per registry are considered. Sorted series rotate across flushes so
large registries do not permanently hide later series; cumulative values are never
converted into sampled increments. `Reporter.SnapshotDropped()` counts omitted snapshot
observations, including budget overflow; a later rotation can export their newer
cumulative value. The SDK transport queue holds eight envelopes; overflow and provider
outages can lose exported telemetry. `Reporter.Dropped()` exposes local signal
budget drops; it is not a provider-delivery receipt. Shutdown flush waits at most
two seconds for SDK delivery. Local diagnostics remain available when export is
disabled. Export never reads terminal contents, files, environment values or raw
logs. SDK hostname/default attributes are removed before export.

Coverage is operational rather than function-level: request traces cover the
configured control API and command execution, including machine pairing, helper
and machine identity renewal, environment/peer/tunnel enrollment, config sync,
connector admission, runtime/tunnel observations, tunnel attachments, private
and browser authorization, inspector authorization, JWKS and revocation refresh.
The same origin restriction applies to these independent native clients.
Encrypted peer transport and
customer tunneled HTTP are not transparently traced. Lifecycle logs describe
failure/recovery, while registry snapshots preserve application/resource state.
Actual SaaS delivery requires a configured project and must be verified separately;
local envelope tests establish serialization and correlation, not delivery to a
live Sentry account.
