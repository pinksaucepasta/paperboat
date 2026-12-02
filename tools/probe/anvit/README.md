# Probes on the anvit host

anvit is the India edge and relay node (`pbh`, region `mumbai`). It also hosts canary machine B and two probes, all in Docker:

| Container | What | Schedule |
|---|---|---|
| `pb-canary-b` | canary machine B (systemd container, `tools/probe/canary-setup.sh`) | always |
| `pb-canary` | access canary controller (`canary.py`, same image as the status probe): the ring steps from B to the next machine, consecutive-failure alerts in `/state/alerts.log` | every minute |
| `pb-status-probe` | status page vantage point B (`status_run.py`): http/tuf checks, relay checks, canary steps run on B | every minute |
| `pb-browser-canary` | browser canary (`browser_canary.py`): Chromium and WebKit through every edge | every 5 minutes |

The probes are non-root, read-only root filesystem, no capabilities, no docker socket, CPU and memory limited, restart
unless stopped. They mount only their own files read-only: the status probe its config, signing key and ssh key, plus canary B's relay
file; the browser canary its console login, ssh key and its own state directory. They reach B over ssh as `pbt` on the internal docker
network `pb-probe` (key in `/etc/paperboat-probe`), not through the docker socket. B shares its signed relay file through the volume
`pb-canary-b-relays` (read-only for the probe).

## Host files

```
/etc/paperboat-probe/status.json            status probe config (tools/probe/status_report.py; key_file /status/status.key,
                                            relay_set_cmd 'cat /relays/peer-network-relays-v1-*.json', probe.env.RUN_B = the ssh prefix below)
/etc/paperboat-probe/status.key             vantage signing key (mounted read-only at /status/status.key, inside the writable
                                            /var/lib/paperboat-probe/status where status_report.py keeps <key_file>.nodes.json)
/etc/paperboat-probe/canary.env             pb-canary: RUN_B (ssh prefix below, with canary.key), CANARY_B = this node's machine, CANARY_A = the next in the ring,
                                            PROBE_STEPS, CANARY_ENV_NAME/VALUE (mode 0600)
/etc/paperboat-probe/canary.key, canary.known_hosts   pb-canary's ssh key (uid 1000) and the canary machine's host key; same names on every node
/etc/paperboat-probe/canary-b.key, canary-b-status.key, canary-b.known_hosts   ssh keys (browser canary uid 10001, status probe uid 1000) for pbt on B, B's host key (mode 0444)
/etc/paperboat-probe/browser-canary.env     CANARY_TUNNEL_URL, CANARY_EDGES, BROWSER_CANARY_CONSOLE, BROWSER_CANARY_RUN
/etc/paperboat-probe/browser-canary/{email,password}   the console account of the browser canary
/var/lib/paperboat-probe/browser-canary     its state (history, console session, shots); ~/.local/state/paperboat-browser-canary
                                            links here because the build host's canary collects the history from that path
```
Files are mode 0400, owned by uid 1000 for the status probe (it must read the canary machine's relay file, which only uid 1000 can) and 10001 for the browser canary. RUN_B / BROWSER_CANARY_RUN is
`ssh -i /config/canary-b.key -o BatchMode=yes -o UserKnownHostsFile=/config/canary-b.known_hosts -o StrictHostKeyChecking=yes pbt@pb-canary-b env HOME=/home/pbt XDG_RUNTIME_DIR=/run/user/1000`.

## Run

```sh
docker network create pb-probe
CANARY_PROBE_KEY=/etc/paperboat-probe/canary-b.key.pub \
CANARY_DOCKER_ARGS='--network pb-probe -v pb-canary-b-relays:/home/pbt/.local/state/paperboat/runtime/peer-network' \
  tools/probe/canary-setup.sh ...                     # a new canary machine B; an existing one is moved with docker commit (below)
COMPOSE_PROFILES=browser docker compose -f tools/probe/anvit/compose.yaml up -d --build   # no profile: the status probe only
```
On a host that also runs the pbh edge and relay, monitoring must never endanger them: every monitoring container has a hard memory
limit (`STATUS_PROBE_MEM`, `BROWSER_CANARY_MEM` override the defaults), `oom_score_adj: 800` and `cpu_shares: 128`; give canary machine B
the same (`CANARY_DOCKER_ARGS='... --oom-score-adj 800 --cpu-shares 128'`). A host with little memory (us-west-1, 1.9 GB) runs no browser canary.
`docker compose down` removes the containers but never `pb-canary-b` (it is not in this project: its identity lives in its filesystem).

Moving the existing B: write the probe key into it (`CANARY_PROBE_KEY` step of canary-setup.sh), `docker stop pb-canary-b`,
`docker commit pb-canary-b pb-canary-b:state`, `docker rename pb-canary-b pb-canary-b-old`, `docker run` the same flags as
canary-setup.sh with `CANARY_DOCKER_ARGS` and the committed image; remove `-old` when the probes are green.

The browser canary pins each link host to one edge without a container per job: Chromium by `--host-resolver-rules`, WebKit through a local SOCKS5 mapper
(`BROWSER_CANARY_LOCAL=1`, `browser_canary.mjs launch`). Playwright reports the address reached (WebKit: the mapper reports its dial),
so the "reached the pinned edge" check is unchanged.

Not tested here: anvit's own edge. A request from anvit to its own public address gets a 503 from the edge (`preview_unserved
stage=forward_failed at=forward_open`, the request never reaches another node) while the same request from any other host is 200, so
the browser canary's `CANARY_EDGES` lists the other edges only; the India edge is covered by the build host's access canary and by
the status page probes. Build contexts are the repository root (`.dockerignore` next to each Dockerfile keeps them small).

Edge/relay nodes (eu-1, us-west-1) run the status probe with a small canary machine whose relay file it reads (volume `pb-canary-b-relays`, mounted at `/relays`; the machine is created with `CANARY_DOCKER_ARGS='-v pb-canary-b-relays:/home/pbt/.local/state/paperboat/runtime/peer-network --oom-score-adj 800 --cpu-shares 128'`), with `node.compose.yaml` as an override:
`/etc/paperboat-probe/status.json` has `vantage: region:<server region id>`, `key_file`, `url`, `nodes_url`, `nodes_cache` (in the writable
`/var/lib/paperboat-probe/status`), `edge_check_url`, `net_urls`, `relay_set_cmd` (`cat /relays/peer-network-relays-v1-*.json`) and no checks or steps (the Worker judges a node only from other regions' probes).

## Canary ring

Every region's canary machine tests the next, with the full set (exec, ssh, send, env, api_auth), so each region pair direction runs once per minute:
oracle `canary-a` → anvit `canary-b` → eu `canary-eu` → us `canary-us` → `canary-a`. The oracle runs a → b itself (`canary.py`); each node's
status probe runs "its" machine → the next in `status.json` `probe.env`, with `CANARY_B` = its own machine, `CANARY_A` = the next one in the ring,
`RUN_A=false`, and `steps` = `exec_b_to_a ssh_b_to_a send_b_to_a env_b_to_a api_auth_b` (`CANARY_ENV_NAME`/`CANARY_ENV_VALUE` as on the oracle).
A failing step names the pair in its error (`canary-eu -> canary-us: ...`). Every send removes the file it delivered from the receiver's Inbox.
A new canary machine receives the ENV value only after a device that holds the vault is unlocked once (`pb env unlock --password-file`).
