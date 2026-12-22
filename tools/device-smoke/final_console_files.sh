#!/bin/bash
# final_console_files.sh HOST CT_A CT_B: F6-06 on the live console. CT_A (user pbt, uid 1000, Docker host HOST) sends a
# unique file to CT_B's Inbox; check-files-machine.js then lists it on that machine's Files screen, downloads it (exact
# bytes), deletes it through the row menu and confirm dialog, and checks an offline machine of the account says so.
# Needs ORIGIN, STATE, PW_CHROMIUM, PW_MODULE (see console/scripts/run-console-check.mjs) and one offline machine on
# the account. Team-request approval on the screen is not covered here.
set -uo pipefail
HOST=${1:?docker host} A=${2:?container A} B=${3:?container B}
ROOT=$(cd "$(dirname "$0")/../.." && pwd)
SMOKE_CT_DOCKER=${SMOKE_CT_DOCKER:-docker}; . "$(cd "$(dirname "$0")" && pwd)/ct_env.sh"; DOCKER=$CT_DOCKER
X() { local ct=$1; shift; ssh -o BatchMode=yes "$HOST" "$DOCKER exec -i -u $CT_USER -w $CT_HOME -e HOME=$CT_HOME -e XDG_RUNTIME_DIR=$CT_RUNDIR $ct bash -lc $(printf '%q' "$*")"; }
STAMP=$(date +%s) NAME=final-files-$STAMP.txt CONTENT=FINAL_FILES_$STAMP
LIST=$(X "$A" '/usr/local/bin/pb machine list --all --json') || { echo "FAIL files: could not list machines"; exit 1; }
SELF_B=$(X "$B" "python3 -c 'import json;print(json.load(open(\".local/state/paperboat/runtime/machine-registration.json\"))[\"machine_id\"])'") || { echo "FAIL files: no machine id in $B"; exit 1; }
PEER=$(python3 -c 'import json,sys;l=json.loads(sys.argv[1])["machines"];print(*[m["alias"] for m in l if m["id"]==sys.argv[2]])' "$LIST" "$SELF_B")
OFFLINE=$(python3 -c 'import json,sys;l=json.loads(sys.argv[1])["machines"];o=[m["id"] for m in l if not m["online"]];print(o[0] if o else "")' "$LIST")
[ -n "$PEER" ] && [ -n "$OFFLINE" ] || { echo "FAIL files: need container B's alias and one offline machine on the account"; exit 1; }
DIAG=$ROOT/tools/device-smoke/results/diagnostics; (umask 077; mkdir -p "$DIAG")
X "$A" "printf %s $CONTENT > $NAME && /usr/local/bin/pb send $NAME --to $PEER --json && rm -f $NAME" >"$DIAG/final-files-send-$STAMP.log" 2>&1 || { echo "FAIL files: could not send the fixture to $PEER; full output in $DIAG/final-files-send-$STAMP.log"; exit 1; }
# the check's full output goes to results/diagnostics as well as the console
node "$ROOT/console/scripts/run-console-check.mjs" "$ROOT/console/scripts/check-files-machine.js" /files \
  "{\"__online\":\"$SELF_B\",\"__offline\":\"$OFFLINE\",\"__file\":\"$NAME\",\"__content\":\"$CONTENT\",\"__delete\":true}" 2>&1 | tee "$DIAG/final-files-$STAMP.log"
status=${PIPESTATUS[0]}
left=$(X "$B" "find . -name $NAME") && [ -z "$left" ] || { echo "FAIL files: $PEER still holds the deleted file${left:+ at $left}"; exit 1; }
exit "$status"
