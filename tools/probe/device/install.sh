#!/bin/sh
# Installs (or updates) the probe device: ONE command on any Linux host with Docker (README.md).
#   tools/probe/device/install.sh <config dir>
# <config dir> holds what only the operator has (README.md "Config"): device.env (see device.env.example), status.json (status.example.json),
# status.key and browser-canary/{email,password}. Safe to run again: a canary machine that exists is kept (its identity lives in its
# filesystem, canary-setup.sh would replace it), every file is rewritten and the controllers are recreated.
#   ROUTE_SET   the pb arguments that set a machine's route to `next` (see below)
#   DOCKER, SETUP, ETC, VAR, OWNER   the docker command, canary-setup.sh, the config and state directories, their owner uid:gid (the test replaces them)
set -eu
here=$(cd "$(dirname "$0")" && pwd)
cfg=${1:?usage: install.sh <config dir>}
D=${DOCKER:-docker} SETUP=${SETUP:-$here/../canary-setup.sh} ETC=${ETC:-/etc/paperboat-probe} VAR=${VAR:-/var/lib/paperboat-probe} OWNER=${OWNER:-1000:1000}
for f in device.env status.json status.key browser-canary/email browser-canary/password; do
  [ -s "$cfg/$f" ] || { echo "install: $cfg/$f is missing (README.md Config)" >&2; exit 2; }
done
. "$cfg/device.env"
: "${CANARY_SERVER:?} ${TOKEN_CMD:?} ${PB:?} ${ACCOUNT_ORIGIN:?} ${BROWSER_CANARY_CONSOLE:?} ${CANARY_ENV_NAME:?} ${CANARY_ENV_VALUE:?}"
# docker compose's env_file rewrites quotes, ` #` and newlines in a value: refuse them instead of probing with a different value
for v in CANARY_SERVER CANARY_ENV_NAME CANARY_ENV_VALUE ACCOUNT_ORIGIN BROWSER_CANARY_CONSOLE ${CANARY_TEAM:+CANARY_TEAM} ${CANARY_TEAM_MACHINE:+CANARY_TEAM_MACHINE}; do
  eval "val=\$$v"
  case $val in *'#'* | *\"* | *\'* | *'
'* | ' '* | *' ') echo "install: $v in device.env holds a quote, #, newline or edge space (docker compose would change it)" >&2; exit 2;; esac
done
[ -x "$PB" ] || { echo "install: PB=$PB is not an executable pb build for this host's architecture" >&2; exit 2; }
$D info >/dev/null 2>&1 && $D compose version >/dev/null 2>&1 || { echo "install: this user cannot run docker and docker compose" >&2; exit 1; }
# The machines send the "next" route header on every server request (CLI and daemon, TUF update checks included), which is how a server
# rollout's front door sends the probes to the NEW server, and they follow the "next" update list, so they always run the newest pb.
# FILL IN: the exact pb command of branch feat/pb-route-switch (a persisted per-machine setting, route=next). It was not pushed when this
# was written; until this line holds it install.sh refuses, so a device can never be installed without the header.
ROUTE_SET=${ROUTE_SET:-}
[ -n "$ROUTE_SET" ] || { echo "install: ROUTE_SET is not set: the pb command that sets route=next (branch feat/pb-route-switch), README.md Route" >&2; exit 2; }
# Every device runs every check, and several devices share one account: its machine names carry its name (its vantage in status.json, letters and digits),
# so `pb exec <name>`, the browser canary's listing and the account probe's sweep never meet another device's machines.
V=$(sed -n 's/.*"vantage": *"\([a-z][a-z0-9]*\)".*/\1/p' "$cfg/status.json" | head -n 1)
case $V in relay | edge | comp | status | pair | cloudflare) V=;; esac; [ "${#V}" -le 24 ] || V=   # at most 24, and not a name the status page already uses (status/lib/nodes.ts DEVICE_NAME)
[ -n "$V" ] || { echo "install: status.json has no \"vantage\" the Worker accepts as a device name (lowercase letters and digits, at most 24, not relay/edge/comp/status/pair/cloudflare; README.md Config)" >&2; exit 2; }
A=${MACHINE_A:-canary-$V-a} B=${MACHINE_B:-canary-$V-b}

# put SRC DEST: a private copy for the containers' uid
put() { cp "$1" "$2.new" && chmod 0400 "$2.new" && chown "$OWNER" "$2.new" && mv -f "$2.new" "$2"; }
mkdir -p "$ETC/browser-canary" "$VAR/canary" "$VAR/status" "$VAR/browser-canary"
chown "$OWNER" "$VAR/canary" "$VAR/status" "$VAR/browser-canary" "$ETC/browser-canary"
put "$cfg/status.json" "$ETC/status.json"; put "$cfg/status.key" "$ETC/status.key"
put "$cfg/browser-canary/email" "$ETC/browser-canary/email"; put "$cfg/browser-canary/password" "$ETC/browser-canary/password"
if [ ! -f "$ETC/canary.key" ]; then
  rm -f "$ETC/canary.key.new" "$ETC/canary.key.new.pub"
  ssh-keygen -q -t ed25519 -N '' -C paperboat-probe -f "$ETC/canary.key.new"
  mv -f "$ETC/canary.key.new.pub" "$ETC/canary.key.pub"; mv -f "$ETC/canary.key.new" "$ETC/canary.key"
fi
chmod 0400 "$ETC/canary.key"; chown "$OWNER" "$ETC/canary.key"; chmod 0444 "$ETC/canary.key.pub"

"$here/network.sh"

# machine CONTAINER NAME TOKEN_CMD [origin]: made once. The tunnel URL of `origin` is the last line canary-setup.sh prints.
tunnel=$(sed -n 's/^CANARY_TUNNEL_URL=//p' "$ETC/canary.env" 2>/dev/null || true)
machine() {
  if $D inspect "$1" >/dev/null 2>&1; then echo "install: $1 exists, kept"; return; fi
  out=$(CANARY_PROBE_KEY=$ETC/canary.key.pub CANARY_DOCKER_ARGS='--network pb-probe --oom-score-adj 800 --cpu-shares 128' CANARY_SERVER=$CANARY_SERVER \
    TOKEN_CMD=$3 "$SETUP" local "$1" "$2" "$PB" ${4:-}) || { echo "install: making $1 failed" >&2; exit 1; }
  [ -z "${4:-}" ] || tunnel=$(printf '%s\n' "$out" | sed -n 's/^CANARY_TUNNEL_URL=//p' | tail -n 1)
}
machine pb-canary-a "$A" "$TOKEN_CMD" origin
machine pb-canary-b "$B" "$TOKEN_CMD"
machine pb-pair "canary-$V-pair" ""   # the account probe enrolls and revokes canary-pair-$V-* machines on it
[ -n "$tunnel" ] || { echo "install: no canary tunnel URL (pb-canary-a was made without one: remove it and run again)" >&2; exit 1; }

# every pb on the device follows the "next" route, on every run (a machine kept from an earlier install gets it too)
for c in pb-canary-a pb-canary-b pb-pair; do $D exec -u pbt -e HOME=/home/pbt "$c" /usr/local/bin/pb $ROUTE_SET >/dev/null || { echo "install: setting the route on $c failed" >&2; exit 1; }; done

# the machines' ssh host keys, read from the machines themselves
tmp=$(mktemp -d); trap 'rm -rf "$tmp"' EXIT; chmod 0700 "$tmp"
for c in pb-canary-a pb-canary-b pb-pair; do
  key=$($D exec "$c" cat /etc/ssh/ssh_host_ed25519_key.pub) && [ -n "$key" ] || { echo "install: cannot read $c's ssh host key (is it running?)" >&2; exit 1; }
  printf '%s %s\n' "$c" "$(printf '%s' "$key" | cut -d' ' -f1,2)" >>"$tmp/hosts"
done
put "$tmp/hosts" "$ETC/machines.known_hosts"
ssh_to() { echo "ssh -i /config/canary.key -o BatchMode=yes -o UserKnownHostsFile=/config/$2 -o StrictHostKeyChecking=yes pbt@$1 env HOME=/home/pbt"; }
RUN_A=$(ssh_to pb-canary-a canary.known_hosts) RUN_B=$(ssh_to pb-canary-b canary.known_hosts)
env_file() { cat >"$tmp/env"; put "$tmp/env" "$ETC/$1"; }
env_file canary.env <<ENV
RUN_A=$RUN_A
RUN_B=$RUN_B
CANARY_A=$A
CANARY_B=$B
CANARY_TUNNEL_URL=$tunnel
CANARY_ENV_NAME=$CANARY_ENV_NAME
CANARY_ENV_VALUE=$CANARY_ENV_VALUE
${CANARY_TEAM:+CANARY_TEAM=$CANARY_TEAM}
${CANARY_TEAM_MACHINE:+CANARY_TEAM_MACHINE=$CANARY_TEAM_MACHINE}
ENV
env_file account.env <<ENV
ACCOUNT_RUN=$(ssh_to pb-pair pair.known_hosts)
ACCOUNT_RUN_SHELL=1
ACCOUNT_SERVER=$CANARY_SERVER
ACCOUNT_ORIGIN=$ACCOUNT_ORIGIN
ACCOUNT_PASSWORD_FILE=/secret/password
ACCOUNT_PREFIX=canary-pair-$V-
ENV
env_file browser-canary.env <<ENV
CANARY_TUNNEL_URL=$tunnel
BROWSER_CANARY_RUN=$RUN_B
BROWSER_CANARY_CONSOLE=$BROWSER_CANARY_CONSOLE
BROWSER_CANARY_MACHINES=${BROWSER_CANARY_MACHINES:-canary-$V-}
ENV

$D compose -f "$here/compose.yaml" up -d --build --force-recreate
echo "install: the probe device is up. Edge addresses it will test: $($D exec pb-canary python3 /opt/probe/status_report.py --edges 2>&1 || true)"
echo "install: the machines run on the next route (README.md Route)"
