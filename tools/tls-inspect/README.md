# TLS-inspection rig

Turns one host into "a laptop on a company network with a TLS-inspecting firewall", so Paperboat can be tested behind
one (L10, design: TLS-in-TLS fallback over the edge's public 443). Linux, macOS (`rig.sh`) and Windows (`rig.ps1`).

| Piece | What the rig does |
|---|---|
| Inspector | mitmproxy 12.2.1 (`mitmdump`, regular/explicit proxy on 127.0.0.1:8899), upstream certificates verified (`ssl_insecure=false`): a self-signed server is refused, like Zscaler or Palo Alto with "block untrusted". `addon.py` logs every CONNECT host:port and every TLS failure (client refused our certificate = pinning; we refused the upstream = self-signed) to `proxy.log`. |
| Trust | The mitmproxy CA in the OS store: Linux `/usr/local/share/ca-certificates` + `update-ca-certificates`; macOS System keychain (trustRoot; the admin-trust right is opened for that one command and put back); Windows `LocalMachine\Root`. |
| Proxy (`up env`) | `HTTPS_PROXY`/`HTTP_PROXY`/`NO_PROXY` for shells (Linux `/etc/environment`; all: `env.sh`/`env.ps1` that `drive.py` sources) and services (Linux `systemctl set-environment`, macOS `launchctl setenv`, Windows machine variables), plus the system proxy: macOS `networksetup` web + secure web proxy on every service; Windows WinHTTP (`netsh winhttp`) and WinINET of the user and of SYSTEM. |
| Proxy (`up pac`) | The system proxy is a PAC URL, `http://127.0.0.1:8899/proxy.pac` (served by the proxy itself, `PROXY 127.0.0.1:8899` for everything not local): macOS `networksetup -setautoproxyurl`, Windows WinINET `AutoConfigURL` (user and SYSTEM); no proxy variables. Linux has no system PAC: `pac` is `env` there. |
| Firewall | Outbound: loopback, replies, DNS to the system resolver and the proxy's own traffic only; all other TCP and UDP dropped (no reject: a company firewall drops). Linux: an `iptables`/`ip6tables` chain `PBRIG` first in OUTPUT, the proxy runs as `nobody` (owner match). macOS: a `pf` ruleset with `user nobody`. Windows: default outbound Block on every profile + allow rules by program (`mitmdump.exe`). |
| Kept for the pool host | The runner's agent and its reverse ssh tunnel stay allowed, or the host is lost: Linux by the agent's cgroup and the tunnel's address; Windows by program (`Runner.*.exe`) and the tunnel's address; macOS (pf matches users, not programs, and the agent runs as the test user) by destination: what is connected at `up`, GitHub's agent hosts as resolved then, the VM's gateway. `status` prints them; nothing of Paperboat's may be among them. |

## Run it by hand (on the host, as root / elevated)

    sudo tools/tls-inspect/rig.sh up env      # or: up pac        Windows: tools\tls-inspect\rig.ps1 up env
    sudo tools/tls-inspect/rig.sh verify      # exit 0 only when: direct HTTPS and a UDP DNS query to 1.1.1.1 fail,
                                              # https://example.com via the proxy works with the OS-trusted mitm CA,
                                              # a local self-signed upstream is refused, the PAC is served
    . /opt/pbrig/env.sh                       # the shell settings (Windows: . C:\pbrig\env.ps1)
    sudo tools/tls-inspect/rig.sh status      # CONNECTed hosts, TLS failures, firewall counters, proxy log tail
    sudo tools/tls-inspect/rig.sh trust       # the mitmproxy CA back into the OS store (untrust: out of it; the proxy keeps intercepting)
    sudo tools/tls-inspect/rig.sh down        # restores proxy settings, CA, firewall; removes /opt/pbrig (C:\pbrig)

`up` needs internet (it downloads mitmproxy) and refuses to run twice; `down` assumes the host had no proxy before
(fresh pool runners) and puts the firewall profile / pf state back as they were.

## Paperboat's flows through it (from the controller)

    ~/bin/runner take --min 40 linuxpool 60 "l10: rigged"     # or macpool / winpool; plus one host for "outside"
    python3 tools/tls-inspect/drive.py --rigged <host> --outside <host> \
        --build ~/e2e-builds/<sha>/<version> [--mode env|pac] [--out DIR]

`--build` holds `pb-linux-amd64`, `pb-darwin-arm64`, `pb-windows-amd64.exe`. Sign-in is the smoke/E2E one without a
person: a one-shot enrollment token of a stored console session (`tools/device-smoke/mint_enrollment_token.mjs`,
default the Free fixture account `smoke.SMOKE_FREE_STATE` in `~/.config/paperboat-dev/targets.json`; `--state` and
`--origin` for another) and `pb pair --enrollment-token-file`. The outside host is installed and paired directly; then
the rig goes up on the rigged host and these flows run, each PASS or FAIL:

| Flow | What |
|---|---|
| rig-verify | `rig verify` (the rig itself holds) |
| install, signin | `pb install`, `pb pair` behind the rig |
| connect | `pb ping <outside>` from the rigged host |
| exec, ssh | rigged → outside: `pb exec` / `pb ssh` echo a marker |
| exec-in, ssh-in | outside → rigged |
| temporary tunnel, tunnel | a local web server on the rigged host, `pb preview --background` and `pb tunnel create`; the URL is fetched from the controller (outside the rig) until it serves the marker |

Evidence in `--out` (default `~/tls-inspect-runs/<time>-<host>`): `results.json`, one log per flow, `proxy.log` and
`rig-status.txt` (every CONNECTed host: everything Paperboat reached went through mitmproxy; the firewall's dropped
TCP/UDP counters: what tried to go around it; Windows: UDP sent per destination from the firewall log, where only DNS
may be ALLOW). Afterwards, always: the web server stops, `pb uninstall --yes` on both hosts (the rigged one behind the
rig), `rig down`, and both machine records are removed by id (`remove_machines.mjs`). Free the hosts yourself.

### Against staging

Staging has no console session, so `--token-cmd` replaces the minting (the token of a machine named `N` is the stdout of
`sh -c "CMD N"`, never printed) and `--server` goes to every `pb install` and `pb pair` (a paired machine stores it, so
`ping`/`exec`/`ssh`/`temporary tunnel`/`tunnel` need no flag). Either option skips the console: no minting, and no
`remove_machines.mjs`; the machine records stay in the staging database (`staging.py reset` clears them). `--server`
needs `--token-cmd`. `staging.py seed` must have run once; `deploy/staging.py` is the one of main.

    python3 tools/tls-inspect/drive.py --rigged <host> --outside <host> --build <dir> \
        --server https://<staging-server> \
        --token-cmd '<your staging enroll command, with its STAGING_* env and targets file set>'

Not covered: `pb connect` (an interactive terminal; `pb ping` stands in), the browser console, transfers.
