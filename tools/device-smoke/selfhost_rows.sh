#!/usr/bin/env bash
# selfhost_rows.sh HOST VERSION    CHECKLIST S4-01..S4-05, S4-07, in smoke.sh's result-line format.
# HOST: an SSH name of a disposable Linux machine with Docker and passwordless sudo on which pbh is
# not installed and TCP 80, 443 and 7277 are free. VERSION: the release under test. The published installer takes the
# newest self-host release; VERSION is the other side of the upgrade-in-place step and the image set that is checked.
# Everything pbh creates is removed again. Every row runs; exit 1 when any failed.
set -uo pipefail
[ $# = 2 ] || { sed -n 2,7p "$0"; exit 2; }
HOST=$1 VERSION=$2
[[ $VERSION =~ ^20[0-9]{2}\.[0-9]{2}\.[0-9]{2}\.(0|[1-9][0-9]*)$ ]] || { echo "bad release version" >&2; exit 2; }
HERE=$(cd "$(dirname "$0")" && pwd); REPO=$(cd "$HERE/../.." && pwd)
. "$HERE/ct_env.sh" # CT_DOCKER: HOST's docker command (SMOKE_CT_DOCKER)
PUBLISHED=${SMOKE_SELFHOST_ORIGIN:?set SMOKE_SELFHOST_ORIGIN to the published self-host installer URL, https://get.<release domain>/selfhost}
NEW_LINE=${SMOKE_SELFHOST_LINE_COMMAND:?set SMOKE_SELFHOST_LINE_COMMAND to a command that prints an unused install line (console, Add server, or admin panel, Add node); remove the nodes there afterwards}
IMAGES=${SMOKE_SELFHOST_IMAGES:-ghcr.io/pinksaucepasta/paperboat}
LOGS=${SMOKE_RESULTS_DIR:-$HERE/results}/selfhost; mkdir -p "$LOGS"; chmod 700 "$LOGS"
SSH=(ssh -o BatchMode=yes -o ConnectTimeout=20 -o ServerAliveInterval=20 "$HOST")
[[ $HOST =~ ^((smoke|test|test)-[A-Za-z0-9._-]+)$ ]] || { echo "'$HOST' is not a throwaway host: these rows remove pbh with its data" >&2; exit 2; }
# refused unless the host answers and has no pbh and no node data: everything removed below is what these rows installed
state=$("${SSH[@]}" 'if command -v pbh >/dev/null || sudo -n test -e /var/lib/paperboat-selfhost; then echo present; else echo absent; fi' </dev/null) || { echo "cannot check $HOST" >&2; exit 2; }
[ "$state" = absent ] || { echo "$HOST already has pbh or node data: not touching it" >&2; exit 2; }
cleanup() { "${SSH[@]}" 'if command -v pbh >/dev/null; then sudo -n pbh uninstall --remove-data --confirm-remove-data >/dev/null 2>&1; fi; rm -rf covf-pbq' </dev/null || echo "cleanup of $HOST failed" >&2; }
trap cleanup EXIT
trap 'exit 130' INT TERM
failed=0
row() { # ID command...
  local id=$1 start=$SECONDS rc=0 detail; shift
  "$@" >"$LOGS/$id.log" 2>&1 </dev/null || rc=$?
  sed -i -E 's/pbj_[A-Za-z0-9_-]+/pbj_<redacted>/g' "$LOGS/$id.log"
  detail=$(grep -E '^(PASS|FAIL)' "$LOGS/$id.log" | tail -2 | tr '\n' ' ')
  if [ $rc = 0 ]; then printf '%-28s %-5s %6ss  %s\n' "$id" PASS $((SECONDS - start)) "${detail:0:150}"
  else failed=1; printf '%-28s %-5s %6ss  %s\n' "$id" FAIL $((SECONDS - start)) "exit $rc: ${detail:-$(tail -1 "$LOGS/$id.log")} (log $LOGS/$id.log)" | cut -c1-300; fi
}

# qualify-fresh-host.sh finds the repository from its own path: this copy is what runs here and is sent to HOST.
mkdir -p "$REPO/.build/covf"; QUALIFY=$REPO/.build/covf/qualify.sh
cp "$REPO/helper/deploy/qualify-fresh-host.sh" "$QUALIFY"

images() { # every service image of VERSION is a multi-arch manifest
  local name arch out rc=0
  for name in server relay edge; do
    out=$("${SSH[@]}" "$CT_DOCKER manifest inspect $IMAGES/$name:$VERSION") || { echo "FAIL $name:$VERSION: no manifest"; rc=1; continue; }
    for arch in amd64 arm64; do grep -qE "\"architecture\": *\"$arch\"" <<<"$out" || { echo "FAIL $name:$VERSION has no linux/$arch"; rc=1; }; done
  done
  [ $rc != 0 ] || echo "PASS server, relay and edge $VERSION are linux/amd64 and linux/arm64"
  return $rc
}
two_lines() { bash -c "$NEW_LINE" && bash -c "$NEW_LINE"; }
fresh_host() {
  local lines; lines=$(two_lines) || { echo 'FAIL no install lines'; return 1; }
  PAPERBOAT_QUALIFY_LINES=$lines DOCKER="$CT_DOCKER" PAPERBOAT_QUALIFY_OLD_TAG=$VERSION timeout 900 sh "$QUALIFY" --ssh "$HOST" --published "$PUBLISHED"
}
on_host() { # qualify arguments: run on HOST, whose Docker holds the throwaway systemd container
  tar -czf - -C "$REPO" tools/fresh-host.sh -C "$REPO/.build/covf" qualify.sh |
    "${SSH[@]}" 'rm -rf covf-pbq && mkdir -p covf-pbq/.build/covf && tar -xzf - -C covf-pbq && mv covf-pbq/qualify.sh covf-pbq/.build/covf/' &&
    two_lines | "${SSH[@]}" "cd covf-pbq && PAPERBOAT_QUALIFY_LINES=\$(cat) DOCKER='$CT_DOCKER' PAPERBOAT_QUALIFY_OLD_TAG=$VERSION timeout 900 sh .build/covf/qualify.sh $* --published $PUBLISHED"
}
commands() { # the line comes first on the same input, never on a command line
  { bash -c "$NEW_LINE" && cat "$HERE/selfhost_commands.sh"; } | "${SSH[@]}" 'IFS= read -r INSTALL_LINE; export INSTALL_LINE; exec sh -s'
}

row selfhost-images images
row selfhost-install:ubuntu fresh_host
row selfhost-install:debian12 on_host --base debian:12
row selfhost-refusal:ubuntu20 on_host --base ubuntu:20.04 --expect-refusal
row selfhost-commands commands
exit $failed
