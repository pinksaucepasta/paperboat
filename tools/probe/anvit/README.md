# Probes on a node host (anvit, eu-1, us-west-1)

Every edge/relay node runs the same monitoring, all in Docker: the node's canary machine and one controller.

| Container | What | Limit |
|---|---|---|
| `pb-canary-b` / `pb-canary-eu` / `pb-canary-us` | the node's canary machine (systemd container, `tools/probe/canary-setup.sh`) | 512 MB |
| `pb-canary` | access canary + status page probe of this vantage (`canary.py`, every minute): the ring steps to the next node's machine, the status checks, alerts | 256 MB |
| `pb-pair-<node>` | the pair machine of the account probe (systemd container, `TOKEN_CMD=` empty: the probe enrolls and revokes `canary-pair-*` machines on it) | 512 MB |
| `pb-account-canary` | account probe (`canary.py --account`, same image as the browser canary): in this node's hour of a three-hour rotation (`ACCOUNT_SLOT` 0/1/2 anvit/eu/us) a WorkOS sign-in, enroll, device login, revoke, sign-out | 768 MB |
| `pb-browser-canary` | browser canary (`browser_canary.py`): headless Chromium (one engine) through the other nodes' edges, every 5 minutes | 400 MB |

Containers are non-root, read-only root filesystem, no capabilities, no docker socket, restart unless stopped, `oom_score_adj` 800 and
`cpu_shares` 128 (the kernel kills monitoring before the pbh edge and relay), and mount only their own files read-only. They reach the canary
machine over ssh as `pbt` on the docker network `pb-probe`, not through the docker socket. The machine shares its signed relay file through the
volume `pb-canary-b-relays` (read-only for `pb-canary`; the volume has that name on every node).

On the canary machine pb is installed once for the computer: `/usr/local/bin/pb`, systemd system services, and the operator gate (only the
operator `pbt` and root may use it; `cli/cmd/pb/operator_gate_unix.go`). Its daemon is given the operator's runtime state root
(`cli/internal/hostruntime/hostinstall/operator_services_unix.go:46-47`) and keeps the relay file in `<stateRoot>/peer-network`
(`cli/internal/hostruntime/runtime/native_peer_unix.go:285`), here `/home/pbt/.local/state/paperboat/runtime/peer-network`: the directory
`pb-canary-b-relays` is mounted on. The file name is a hash of issuer, account and endpoint, and nothing removes an older one: if two
`peer-network-relays-v1-*.json` files are present, keep the newest and delete the other on the canary machine (with two, the relay checks
fail with `relay set unreadable`).

## Host files

```
/etc/paperboat-probe/status.json     status config (tools/probe/status_report.py): vantage, key_file /status/status.key, url, alert_url, checks, steps
                                     (probe.sh step -> status unit), relay_set_cmd 'cat /relays/peer-network-relays-v1-*.json'; edge_check_url and
                                     the `tunnel_url` check hold this node's tunnel URL; runtime_base_domain (set after edge/relay carrier-tunnel
                                     deploy) enables per-node `carrier_tunnel` checks for anvit/eu-1/us-west-1 (`to=edge`, `Origin` 403, `to=unknown` 404, `to=relay`)
/etc/paperboat-probe/status.key      the vantage's signing key (mounted at /status/status.key inside the writable /var/lib/paperboat-probe/status,
                                     where status_report.py keeps <key_file>.nodes.json)
/etc/paperboat-probe/canary.env      pb-canary (mode 0600): RUN_B (ssh prefix below), CANARY_B = this node's machine, CANARY_A = the next in the ring,
                                     PROBE_STEPS, CANARY_ENV_NAME/VALUE, CANARY_TUNNEL_URL, and the per-node steps (see Canary ring)
/etc/paperboat-probe/canary.key, canary.known_hosts   pb-canary's ssh key (uid 1000) for pbt on the canary machine, and its host key
/etc/paperboat-probe/account.env, pair.known_hosts    the account probe's config (ACCOUNT_RUN = ssh prefix to the pair machine) and that machine's host key
/etc/paperboat-probe/browser-canary.env, browser-canary/{email,password}   the browser canary's config (CANARY_TUNNEL_URL, CANARY_EDGES = the other nodes' edges, BROWSER_CANARY_RUN = RUN_B's ssh prefix) and console login
/var/lib/paperboat-probe/{canary,status,browser-canary}   state (alerts.log, alerts.spool, history, status.json)
```
Files are mode 0400, owned by uid 1000 (the canary machine's relay file is readable by that uid only, so every monitoring container runs as 1000). RUN_B is `ssh -i /config/canary.key -o BatchMode=yes -o UserKnownHostsFile=/config/canary.known_hosts -o StrictHostKeyChecking=yes pbt@<canary container> env HOME=/home/pbt`. RUN_B, ACCOUNT_RUN and BROWSER_CANARY_RUN do not export `XDG_RUNTIME_DIR`: the daemon is a system service and its socket is under the state root, not the login session.

## Run

```sh
tools/probe/anvit/network.sh    # creates pb-probe with IPv6 when the host has a default IPv6 route, IPv4 only otherwise; recreates it (containers reattached) when that changed
CANARY_PROBE_KEY=/etc/paperboat-probe/canary.key.pub \
CANARY_DOCKER_ARGS='--network pb-probe -v pb-canary-b-relays:/home/pbt/.local/state/paperboat/runtime/peer-network --oom-score-adj 800 --cpu-shares 128' \
  tools/probe/canary-setup.sh ...                     # a new canary machine; an existing one is moved with docker commit (below)
docker compose -f tools/probe/anvit/compose.yaml up -d --build
```
Monitoring must never endanger the edge and relay: hard memory limits (`CANARY_MEM`, `BROWSER_CANARY_MEM`, `ACCOUNT_CANARY_MEM` override the defaults) and the priorities
above, the same on every node. `docker compose down` never removes a canary machine (its identity lives in its filesystem).

Moving an existing machine: write the probe key into it (`CANARY_PROBE_KEY` step of canary-setup.sh), `docker stop`, `docker commit <machine> <machine>:state`,
`docker rename <machine> <machine>-old`, `docker run` the same flags as canary-setup.sh with `CANARY_DOCKER_ARGS` and the committed image; remove `-old` when green.

## After recreating a canary

1. A new tunnel has a new URL. Update every file that holds it: `canary.env` (`CANARY_TUNNEL_URL`), `browser-canary.env`, and
   `/etc/paperboat-probe/status.json` (`edge_check_url` and the `tunnel_url` check).
2. Refresh `canary.known_hosts` and `pair.known_hosts`: a new machine has new SSH host keys.
3. Unlock the env vault on the new machine, as `pbt`: `pb env unlock` (unattended: `--password-file <file>`).
4. If the new machine is `canary-t`: transfer it to the team again (`pb team machine transfer-to-team <team> <machine-id> --confirm <machine-id>
   --generation N`) and recreate its exec grant to the canary account (`pb team machine grant <team> <machine-id> --member <member>
   --capability exec --generation N`).
5. Tag the machine's Sentry/GlitchTip reports `canary`: `tools/probe/canary-setup.sh` does it before `pb install`; a machine recreated by
   other means: `tools/probe/anvit/canary-sentry-env.sh <machine containers>` (machines: `pb-canary-<node>`, `pb-pair-<node>`, anvit also
   `pb-canary-t`). The controller containers carry `PB_SENTRY_ENVIRONMENT=canary` in `compose.yaml`; the `pb` the probes run on the
   machines gets it from the machine (`/etc/environment`, ssh commands do not forward the controller's environment).
6. Recreate the controller containers with `docker compose -f tools/probe/anvit/compose.yaml up -d`: `docker restart` does not re-read
   `env_file`. If only a mounted file changed (`status.json`, a `known_hosts`), add `--force-recreate`.

## Canary ring

Each node's canary machine tests the next, with the full set (exec, ssh, send, env, api_auth), so every region pair direction runs once a minute:
anvit `canary-b` → eu `canary-eu` → us `canary-us` → `canary-b`. Nothing runs on the build host. `pb-canary` runs probe.sh's B-driven steps:
`CANARY_B` = its own machine, `CANARY_A` = the next one in the ring, `RUN_A=false`, `PROBE_STEPS` = `exec_b_to_a ssh_b_to_a send_b_to_a env_b_to_a api_auth_b`
(`CANARY_ENV_NAME`/`CANARY_ENV_VALUE` hold the managed ENV fixture). A failing step names the pair in its error (`canary-eu -> canary-us: ...`).
Every send removes the file it delivered from the receiver's Inbox. A new canary machine receives the ENV value only after its env vault is
unlocked once (above).

Each node has its own standing tunnel, named `canary-<node>`: the server allows one tunnel of a given name per account
(`server/internal/db/migrations/048_workspace_ownership.sql:8`), so only one node could hold `canary`. The `origin` step of
`canary-setup.sh` still creates `canary`; for a node, delete that one and run `pb tunnel create canary-<node> --port 18099 --wait --json`.

Which steps run where (`PROBE_STEPS`): every node runs the ring steps plus the node-local ones (origin, preview with the verdict and WebSocket hold through the NEXT node's edge, the standing tunnel through the DNS addresses and that edge); `console_reads` only on anvit and `team_exec` (the team machine `canary-t`, a team-owned machine on anvit) only on us. `CANARY_SELF_EDGE` keeps a node's own public edge address out of its DNS lists (anvit's answers its own host with 503; the previous node in the ring covers it).

Alerts (red and recovery lines) go to `/state/alerts.log` and, through the spool `/state/alerts.spool`, to the status Worker (`alert_url`,
signed with the vantage key); lines it did not take are sent again next run.

## Browser canary

One engine, Playwright's headless Chromium (chromium-headless-shell): it is there to catch a broken deploy, the E2E suite covers browser
compatibility. Measured on anvit over 22 runs: cgroup memory.peak 307 MB for chromium-headless-shell against 604 MB for WebKit alone (same checks, both passed every run); a 300 MB limit passed 3 of 3 runs on us-west-1 but OOM-killed one eu-1 run (browser job 'Page crashed', 12-02 14:55Z), so the limit is 400 MB on all three nodes. It pins each link host to one edge without a container per job by `--host-resolver-rules` (`BROWSER_CANARY_LOCAL=1`,
`browser_canary.mjs launch`); Playwright reports the address reached, so the "reached the pinned edge" check is unchanged. A node's own edge answers itself on eu-1 and us-west-1; anvit's own public address gets a 503
(`preview_unserved stage=forward_failed at=forward_open`), so anvit's `CANARY_EDGES` lists the other edges only. Build contexts are the repository root
(`.dockerignore` next to each Dockerfile keeps them small).
