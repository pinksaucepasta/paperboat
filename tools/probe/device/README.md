# The probe device

All of Paperboat's probes run on ONE Linux host with Docker, outside every region they check. The region nodes (edge + relay) run nothing else.
This is our own operations tooling (nothing here is part of `pb`, `pbh` or the server); the status page it feeds is `status/`.

| Container | What | Limit |
|---|---|---|
| `pb-canary-a`, `pb-canary-b` | the two canary machines (systemd containers, `tools/probe/canary-setup.sh`): the user paths run between them (`exec`, `ssh`, `send`, ENV, signed-in API read, a preview, the console's reads, the standing tunnel) | 768 MB each |
| `pb-pair` | the account probe's pair machine (`TOKEN_CMD` empty: the probe enrolls and revokes `canary-pair-*` machines on it) | 768 MB |
| `pb-canary` | access canary + status page probe (`canary.py` every 2 minutes, `status_run.py` every minute): the steps above, the checks of every region, alerts | 256 MB |
| `pb-account-canary` | account probe (`canary.py --account`, the browser image), once an hour: WorkOS sign-in, enroll, device login, revoke, sign-out | 768 MB |
| `pb-browser-canary` | browser canary (`browser_canary.py`): headless Chromium (one engine) through every edge's own address, every 5 minutes | 400 MB |

Containers are non-root, read-only root filesystem, no capabilities, no docker socket, restart unless stopped, `oom_score_adj` 800 and
`cpu_shares` 128, and mount only their own files read-only. They reach the canary machines over ssh as `pbt` on the docker network `pb-probe`.
On a canary machine pb is installed once for the computer: `/usr/local/bin/pb`, systemd system services, the operator gate (only `pbt` and root
may use it; `cli/cmd/pb/operator_gate_unix.go`). The one-service pb keeps the machine's signed relay set in
`/var/lib/paperboat/user/runtime/peer-network/`, and `relay_set_cmd` reads it there over the same ssh. The file name is a hash of issuer, account and
endpoint and nothing removes an older one: with two `peer-network-relays-v1-*.json` present keep the newest and delete the other on the machine
(with two, the relay checks fail with `relay set unreadable`).

## What it covers

- **Every edge by its own address.** `with-edges.sh` sets `CANARY_EDGES` from the status Worker's node list (`status_report.py --edges`: every IPv4 of every
  edge node), so a region enrolled in the admin panel is probed from its first run and nobody keeps an address list. `probe.sh` fetches one fresh preview
  through each address (`edge_<address>`), holds a WebSocket for 90 s through each (`ws_<address>`), and the browser canary loads the console's links through
  each. A list that cannot be fetched fails the run.
- **Every relay pinned.** `status_report.py` checks each relay's TLS port with the key the signed relay set names for it (`relay_set_cmd`) and the
  `401 relay authorization required` body, never the public roots.
- **The user paths** (`exec`, `ssh`, `send`, ENV, `api_auth`, preview, tunnel, console reads, the optional team fixture) run between the two local machines,
  once, from the device's own place. They are no longer one run per region: nothing here proves exec across a region pair. Each region is covered by its
  edge and relay checks, and the status page shows exec, SSH and Send as single rows, not per region.

## Install (one command)

```sh
tools/probe/device/install.sh <config dir>
```

On the new host (Docker with the compose plugin; run as root; a checkout of this repository). It is safe to run again: a machine that exists is
kept (its identity lives in its filesystem), every file is rewritten, the controllers are recreated. It writes `/etc/paperboat-probe` and
`/var/lib/paperboat-probe`, makes the docker network (`network.sh`: IPv6 when the host has a default IPv6 route), makes the
three machines with `canary-setup.sh` (the canary tunnel included), and runs `docker compose -f tools/probe/device/compose.yaml up -d --build`.
It also sets every pb on the device to the next route (`pb config set route next`): see Route below.

### Config

`<config dir>` holds what only the operator has, mode 0600, outside the repository:

| File | What |
|---|---|
| `device.env` | `CANARY_SERVER`, `PB` (the release's pb for this host's architecture), `TOKEN_CMD`, the ENV fixture, the console origins (`device.env.example`) |
| `status.json` | the status config (`status.example.json`): `vantage` `device`, `key_file` `/status/status.key`, the Worker's URLs, `net_urls`, the checks, `relay_set_cmd`, `edge_check_url`, `runtime_base_domain` (optional: per-node carrier-tunnel checks), `steps` (probe.sh step to status unit). Start from a node's current `/etc/paperboat-probe/status.json`: set `vantage`, drop what was per node (`edge_check_url` and `nodes_cache` can stay), and replace `steps` with the one in the example: a node's mapped the `*_b_to_a` steps, the device runs `exec_a_to_b`, `ssh_a_to_b`, `send_a_to_b`, `env_exec` and `api_auth_a` |
| `status.key` | the vantage's signing key: the Worker's `PROBE_KEYS` holds the same key under the device's name (`status/deploy.sh` reads it from `probe-<name>.key`) |
| `browser-canary/{email,password}` | the console login of the browser canary and the account probe |

`TOKEN_CMD` (the enrollment token on stdout only) is minted with the account probe's console session:
`ORIGIN=<console origin> STATE=<its storage state> node tools/device-smoke/mint_enrollment_token.mjs`. The team fixture (`CANARY_TEAM`, `CANARY_TEAM_MACHINE`)
is optional; make its machine with `canary-setup.sh`, transfer it to the team (`pb team machine transfer-to-team <team> <machine-id> --confirm <machine-id>
--generation N`) and grant it to the canary account (`pb team machine grant <team> <machine-id> --member <member> --capability exec --generation N`).

The canary account's public links must be open to anyone, because the probes fetch them with plain requests and a Free account's links are closed to code.
Once per account: `python3 tools/device-smoke/operator_fixture.py public-links --account <account.id of pb auth status --json> --api <API origin>`.

### Host files (written by `install.sh`)

```
/etc/paperboat-probe/status.json     status config (tools/probe/status_report.py)
/etc/paperboat-probe/status.key      the vantage's signing key (mounted at /status/status.key, writable /var/lib/paperboat-probe/status holds <key_file>.nodes.json and .alerts.json)
/etc/paperboat-probe/canary.env      pb-canary: RUN_A/RUN_B (the ssh prefixes), CANARY_A/B (the machines' names), CANARY_TUNNEL_URL, CANARY_ENV_NAME/VALUE, the team fixture
/etc/paperboat-probe/canary.key(.pub), machines.known_hosts   the controllers' ssh key for pbt on the machines, and the machines' host keys
/etc/paperboat-probe/account.env     ACCOUNT_RUN (ssh prefix to pb-pair), ACCOUNT_SERVER, ACCOUNT_ORIGIN, ACCOUNT_PASSWORD_FILE
/etc/paperboat-probe/browser-canary.env, browser-canary/{email,password}   CANARY_TUNNEL_URL, BROWSER_CANARY_RUN (RUN_B's prefix), BROWSER_CANARY_CONSOLE, and the console login
/var/lib/paperboat-probe/{canary,status,browser-canary}   state (alerts.log, alerts.spool, history, status.json)
```

Files are mode 0400, owned by uid 1000 (every monitoring container runs as 1000). RUN_A and RUN_B do not export `XDG_RUNTIME_DIR`: the daemon is a system
service and its socket is under the state root. Hard memory limits (`CANARY_MEM`, `BROWSER_CANARY_MEM`, `ACCOUNT_CANARY_MEM` override the defaults) and the
priorities above keep monitoring from endangering anything else on the host. `docker compose down` never removes a canary machine.

## Which vantage this is, and what the status page does with it

The device is a vantage named by `status.json`'s `vantage` (lowercase letters and digits; `device` in the example): the name in the Worker's `PROBE_KEYS` and the prefix of its units (`status/config/components.ts`). It feeds **only the admin view and our alerts**, never the public page: the public
page is decided by the Worker's own outside checks alone (`status/README.md` rules 9 and 11). What the device decides are the `admin` components: sign-in start
and signed-in read, exec, ssh, send, ENV delivery, previews, the public tunnel, and the full check of every relay and edge (`device:relay:<id>`,
`device:edge:<id>`). One vantage decides each, red after 3 failed checks in a row, green after 5 passes; a runner that fails or times out reports nothing for
the steps it did not run (those units go "delayed", never red, `status_report.py step_results`). The Worker mails the operator when one of these turns red or
is back (`status/README.md` "Alerts for us"), besides the canary's own alert lines (`alerts.log`). Its `checks` in `status.json` are only the units it owns
(`status.example.json`): the plain API, console, download and website checks are the Worker's `CHECKS`.

## Several devices

Install the same stack on as many hosts as you like: **every device runs every check** (nothing is split between them) and the admin panel's Status section shows each one in its own section (last report, its checks and their states, which device saw a failure). Nothing is combined across devices. A canary alert names its device (the Worker's mail subject and log carry the vantage) and so does a state alert.
- Add a device: choose its name (lowercase letters and digits, at most 24, unique, not `relay`, `edge`, `comp`, `status`, `pair` or `cloudflare`: `install.sh` and `status/deploy.sh` refuse those), put `probe-<name>.key` beside the other keys of `status/deploy.sh` and run it (this adds the name to the Worker's `PROBE_KEYS`; the page accepts the device within a minute), set `vantage` to the name in the device's `status.json`, and run `install.sh` on it. The machine names carry the name (`canary-<name>-a`, `-b`, `-pair`), the account probe's sweep only touches `canary-pair-<name>-*` (an account probe run without `ACCOUNT_PREFIX` sweeps every `canary-pair-*`: run none) and the browser canary lists only `canary-<name>-*`, so devices never meet each other's machines in the shared account.
- Remove a device: stop its stack (`docker compose -f tools/probe/device/compose.yaml down`), delete `probe-<name>.key` and run `status/deploy.sh`: its units, states and heartbeat leave the admin view within a minute. Revoke its `canary-<name>-*` machines in the console.

## Route: how a server rollout reaches the probes, and which pb they run

`install.sh` sets the route of every pb on the device (the two canary machines and the pair machine) to `next` with
`pb config set route next`. The setting is persisted, and both the CLI and the daemon send it as a header on every server request, TUF update checks
included. So during a server rollout the front door sends everything the probes do (the canary machines' daemons and commands, the account probe) to the
NEW server by that header, wherever the device's address is, and the probes' own status checks (curl and the Worker posts) are the plain HTTP checks the
front door treats like any client. The machines also follow the TUF "next" update list, so they always run the newest pb; `deploy/release.py`'s `clients` step
still installs the release's pb on them.

## After recreating a canary machine

1. A new tunnel has a new URL: `CANARY_TUNNEL_URL` in `canary.env` and `browser-canary.env`, and the `tunnel_url` and `edge_check_url` checks in `status.json`.
2. Refresh `machines.known_hosts`: a new machine has new SSH host keys (`install.sh` rewrites it from the machines).
3. Unlock the env vault on the new machine, as `pbt`: `pb env unlock` (unattended: `--password-file <file>`).
4. Tag the machine's Sentry/GlitchTip reports `canary`: `canary-setup.sh` does it before `pb install`; a machine recreated by other means:
   `tools/probe/device/canary-sentry-env.sh pb-canary-a pb-canary-b pb-pair`.
5. Recreate the controllers: `docker compose -f tools/probe/device/compose.yaml up -d --force-recreate` (`docker restart` does not re-read `env_file`).
6. Upgrading `pb` on the machines is `deploy/release.py`'s `clients` step (`canary_machines` in the release config lists the device's three containers).

## Browser canary

One engine, Playwright's headless Chromium (chromium-headless-shell): it is there to catch a broken deploy, the E2E suite covers browser compatibility.
Measured over 22 runs: cgroup memory.peak 307 MB for chromium-headless-shell against 604 MB for WebKit alone; a 300 MB limit OOM-killed one run ('Page
crashed'), so the limit is 400 MB. It pins each link host to one edge without a container per job by `--host-resolver-rules` (`BROWSER_CANARY_LOCAL=1`,
`browser_canary.mjs launch`); Playwright reports the address reached, so the "reached the pinned edge" check is unchanged. Build contexts are the repository
root (`.dockerignore` next to each Dockerfile keeps them small). The browser canary lists previews of the machines named `canary-*`
(`BROWSER_CANARY_MACHINES`), which is why the device's machines are `canary-<device>-a`, `canary-<device>-b` (and `canary-<device>-pair`), the device being `status.json`'s `vantage`.

Alerts (red and recovery lines) go to `/state/alerts.log` and, through the spool `/state/alerts.spool`, to the status Worker (`alert_url`, signed with the
vantage key); lines it did not take are sent again next run.

**The status page itself.** After every access run the canary reads the public page's own data (`/api/page` at the origin of `status.json`'s `url`) and fails the
step `statuspage` when its newest decision (`at`, the Worker's last cron run, judged against the `now` in the same answer) is more than 5 minutes old, when the
page cannot be read, or when it has no decision. Like the browser canary it alerts after two runs in a row (about 7 to 9 minutes after the cron stops), says
`RECOVERED` when the page is fresh again, shows in the admin panel's canary health, and never sets the canary's `red` (the deploy gate reads that: a dead
status page must not refuse the deploy that fixes it). The Worker has no dependency on this check. **Limit:** the alert line travels the device's usual
path (`alerts.log`, then the Worker's alert endpoint, then the relay): a cron that throws on every run still leaves the API able to take and mail it, but a
Worker that is down, over its free-tier cap or without its D1 database cannot, and then the line waits in `alerts.log`/`alerts.spool` until it can. A channel
that does not pass through the Worker needs `CANARY_ALERT_THREAD` and the `t3` CLI on the device, which the container does not have.

## Moving the probes off the region nodes (one time, by hand)

Not a script and not part of any product: these are the exact commands, read from what runs on anvit, eu-1 and us-west-1 on 2026-12-15 (compose project
`pb-probe` built from `~/probe-build-8fd53819` (anvit: `/home/ubuntu/...`, eu-1 and us-west-1: `/root/...`); no systemd timers, no cron entries). Run them
only when the device is live and green: the Worker is deployed with the `device` vantage and its key, `status.json`'s `vantage` is `device`, the admin Status
section shows the device's last report under a minute old with its internet up, every probe-device check there is operational, and one release `canary` run is green
(`deploy/gated-deploy.py --canary-host <probe device>`). Cutover order: deploy the Worker (`status/deploy.sh`) and start the device in the same session
(`install.sh`); the device's checks show "delayed" in the admin view until its first report (the public page does not depend on it); then update `canary_host`/`vantages`/`canary_machines` in the release config
(`deploy/release.example.json`). Edge and relay (`paperboat-pbh-*` containers, `ghcr.io/pinksaucepasta/paperboat/*` and `paperboat-{edge,relay}:*` images)
are never touched.

On each node, as root (anvit: `pb-pair-b pb-canary-t pb-canary-b pb-canary-b-old`; eu-1: `pb-pair-eu pb-canary-eu`; us-west-1: `pb-pair-us pb-canary-us`):

```sh
# 1. Look first: only pb-* containers are removed, never paperboat-pbh-*
docker ps -a --format '{{.Names}} {{.Image}}' | grep -E '^pb-'
# 2. Containers: controllers, then the canary machines (the machines' identity is gone with them)
docker rm -f -v pb-browser-canary pb-account-canary pb-canary pb-pair-b pb-canary-t pb-canary-b pb-canary-b-old 2>/dev/null   # use this host's machine names
# 3. Images: the probes' own, then the leftovers of their builds
docker rmi pb-browser-canary:local pb-canary-controller:local pb-status-probe:local pb-canary:latest pb-canary-b:state-20261202 pb-canary-t:state-20261202 2>/dev/null
docker images -f dangling=true --format '{{.ID}} {{.CreatedAt}} {{.Size}}'      # anvit: 18 untagged probe builds (3.67GB browser, 225MB controller) from 2026-12-02; nothing else may be listed
docker image prune -f
docker rmi mcr.microsoft.com/playwright:v1.65.1-noble 2>/dev/null               # the browser image's base (anvit only)
docker builder prune -f
# 4. Network and volume
docker network rm pb-probe; docker volume rm pb-canary-b-relays
# 5. Config, state, checkouts (and anvit's browser-state symlink, the previous build tree)
rm -f /root/.local/state/paperboat-browser-canary
rm -rf /etc/paperboat-probe /var/lib/paperboat-probe /root/probe-build-8fd53819 /home/ubuntu/probe-build-8fd53819 /home/ubuntu/probe-build-8fd53819.prev-*
# 6. Check: nothing probe-shaped is left, edge and relay still run
docker ps -a --format '{{.Names}}' | grep -vE '^paperboat-pbh-' ; docker images --format '{{.Repository}}:{{.Tag}}' | grep -E '^pb-' ; docker network ls | grep pb-probe
docker ps --format '{{.Names}} {{.Status}}' | grep paperboat-pbh-
```

Then revoke the retired canary machines in the canary account, from the device (their records stay as offline machines otherwise): `canary-b`, `canary-t`,
`canary-eu`, `canary-us` (`ssh pbt@pb-canary-a`, `pb machine list`, `pb machine revoke <id>` by exact id; `canary-pair-*` are removed by the account probe's own
cleanup), and recreate `canary-t`'s team transfer and exec grant on the device if the team fixture is used. Memory the probes held is released on the
node the moment step 2 ends (`docker stats`, `free -m`).
