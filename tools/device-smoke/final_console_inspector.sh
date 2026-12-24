#!/bin/bash
# final_console_inspector.sh HOST CONTAINER: the F17 console checks on the live console against a temporary tunnel served from
# CONTAINER on Docker host HOST (user pbt, uid 1000): the inspector page (live list, filters, headers, replay, clear),
# a HOLD-second hold with no reconnect, and a paperboatd restart with the page open. Each gets its own fresh temporary tunnel, which
# is stopped by exact id afterwards. Needs ORIGIN, STATE, PW_CHROMIUM, PW_MODULE (see console/scripts/run-console-check.mjs).
set -uo pipefail
HOST=${1:?docker host} CT=${2:?container}
ROOT=$(cd "$(dirname "$0")/../.." && pwd)
SMOKE_CT_DOCKER=${SMOKE_CT_DOCKER:-docker}; . "$(cd "$(dirname "$0")" && pwd)/ct_env.sh"; DOCKER=$CT_DOCKER
X() { ssh -o BatchMode=yes "$HOST" "$DOCKER exec -i -u $CT_USER -w $CT_HOME -e HOME=$CT_HOME -e XDG_RUNTIME_DIR=$CT_RUNDIR $CT bash -lc $(printf '%q' "$*")"; }
FAILED=0 STAMP=$(date +%s)
ID= PHOST=
started() { # started NAME: a fresh temporary for step NAME, or a FAIL line for it (never a silent skip)
  new_temporary && return 0
  echo "FAIL $1: could not start a temporary"; FAILED=1; return 1
}
new_temporary() { # new_temporary: a fresh background temporary of a marker origin; sets ID and PHOST
  X 'curl -fs -o /dev/null http://127.0.0.1:8080/ || (nohup python3 -m http.server 8080 >/dev/null 2>&1 &) ; sleep 1' >/dev/null
  local json
  json=$(X 'timeout 120 /usr/local/bin/pb preview 8080 --background --ttl 30m --json') || return 1
  ID=$(python3 -c 'import json,sys;d=json.loads(sys.argv[1]);print(d.get("data",d)["id"])' "$json") || return 1
  PHOST=$(python3 -c 'import json,sys;d=json.loads(sys.argv[1]);print(d.get("data",d)["stable_endpoint"].split("//")[1])' "$json")
}
stop_temporary() { X "/usr/local/bin/pb tunnel delete $ID --json >/dev/null 2>&1" || true; }
DIAG=$ROOT/tools/device-smoke/results/diagnostics; (umask 077; mkdir -p "$DIAG")
step() { # step NAME COMMAND...
  local name=$1 out; shift
  out=$("$@" 2>&1); local code=$?
  [ $code = 0 ] || printf '%s\n' "$out" >"$DIAG/final-inspector-$name-$STAMP.log" # the full output, private
  printf '%s %s: %s\n' "$([ $code = 0 ] && echo PASS || echo FAIL)" "$name" "$(grep -m2 FAIL <<<"$out" | tr '\n' ' ' ; tail -n1 <<<"$out")"
  [ $code = 0 ] || FAILED=1
}

new_temporary || { echo "FAIL inspector-page: could not start a temporary tunnel"; exit 1; }
step inspector-page node "$ROOT/console/scripts/run-console-check.mjs" "$ROOT/console/scripts/check-tunnel-inspector.js" "/temporaries/$ID/inspect" "{\"__temporaryHost\":\"$PHOST\"}"
stop_temporary
started inspector-hold && step inspector-hold env HOLD=${HOLD:-300} node "$ROOT/console/scripts/check-tunnel-inspector-hold.mjs" "$ID" "$PHOST"
stop_temporary
started inspector-restart && step inspector-restart env \
  RESTART_CMD="ssh $HOST '$DOCKER exec $CT systemctl restart paperboatd.service'" \
  STOP_CMD="ssh $HOST \"$DOCKER exec -u $CT_USER -w $CT_HOME -e HOME=$CT_HOME -e XDG_RUNTIME_DIR=$CT_RUNDIR $CT /usr/local/bin/pb tunnel delete <id> --json\" >/dev/null" \
  node "$ROOT/console/scripts/check-tunnel-inspector-restart.mjs" "$ID" "$PHOST"
stop_temporary
exit $FAILED
