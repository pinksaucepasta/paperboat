#!/bin/bash
# final_fresh.sh up|down HOST STAMP [TEAMMATE_MINT]: the run's own machines for the final re-check, on a Docker host (Linux test machine).
#   up    three fresh containers, each installed with the published one-liner (the official Latest) and freshly enrolled in the
#         run's throwaway account (FRESH_MINT: a pb signed in to it, set up by final_recheck.py): final-a-STAMP as fx-a and
#         final-b-STAMP as fx-b (a usable pair: fx-a runs a command on fx-b), final-c-STAMP as fx-c, stopped at once so the
#         account has an offline machine. Prints MACHINE_ID= and OFFICIAL_<container>=<version> lines; exit 1 if the pair is not usable.
#         With TEAMMATE_MINT (a pb signed in to a SECOND throwaway account) a fourth container final-d-STAMP as fx-d is installed
#         and enrolled in that account: the teammate's machine (team member, F9 accessor).
#   down  removes the containers. Their machines go with the throwaway account.
. "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/ct_env.sh"
set -uo pipefail
MODE=${1:?up|down} HOST=${2:?host} STAMP=${3:?stamp} MINT2=${4:-}
HERE=$(cd "$(dirname "$0")" && pwd)
DIAG=$HERE/results/diagnostics; (umask 077; mkdir -p "$DIAG")
redact() { sed -E "s/[A-Za-z0-9_+\/=-]{24,}/<redacted>/g"; }
SHIM=; [ "${SMOKE_CT_DOCKER:-}" = docker ] && SHIM='sudo() { shift; "$@"; }'
if [ "$MODE" = down ]; then # every container's journal into results/diagnostics before it is removed
  ssh "$HOST" "for c in final-a-$STAMP final-b-$STAMP final-c-$STAMP final-d-$STAMP; do echo == \$c; $CT_DOCKER exec \$c journalctl --no-pager 2>&1 | tail -n 3000; done" 2>&1 | redact >"$DIAG/final-fresh-$STAMP.journal.log" || true
  ssh "$HOST" "$CT_DOCKER rm -f final-a-$STAMP final-b-$STAMP final-c-$STAMP final-d-$STAMP >/dev/null 2>&1; true"
  exit 0
fi
: "${FRESH_MINT:?the pb of the fresh throwaway account}"
{ echo "FRESH_MINT=$FRESH_MINT MINT2=$MINT2 STAMP=$STAMP"; echo "$SHIM"; ct_env_remote; cat "$HERE/fresh_pair_lib.sh"; cat <<'REMOTE'; } | ssh "$HOST" "bash -s" 2>&1 | tee >(redact >"$DIAG/final-fresh-$STAMP.log")
set -euo pipefail
fresh_official final-a-$STAMP fx-a
fresh_official final-b-$STAMP fx-b
fresh_official final-c-$STAMP fx-c
[ -z "$MINT2" ] || FRESH_MINT=$MINT2 fresh_official final-d-$STAMP fx-d
$CT_DOCKER stop final-c-$STAMP >/dev/null
X="$CT_DOCKER exec -u $CT_USER -e HOME=$CT_HOME -e XDG_RUNTIME_DIR=$CT_RUNDIR"
ready=
for i in $(seq 1 24); do $X final-a-$STAMP timeout 40 $CT_HOME/.local/bin/pb exec fx-b -- true >/dev/null 2>&1 && ready=1 && break; sleep 5; done
[ -n "$ready" ] || { echo "the fresh pair is not usable: fx-a cannot run a command on fx-b"; exit 1; }
# the stopped machine shows offline only after the server's heartbeat timeout
for i in $(seq 1 60); do
  $X final-a-$STAMP $CT_HOME/.local/bin/pb machine list --all --json | python3 -c 'import json,sys;sys.exit(0 if any(m["alias"]=="fx-c" and not m["online"] for m in json.load(sys.stdin)["machines"]) else 1)' && exit 0
  sleep 5
done
echo "fx-c did not show offline within 5 minutes"; exit 1
REMOTE
