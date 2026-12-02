#!/usr/bin/env bash
# Production canary (R-06): one pass of the core paths between two dedicated canary machines A and B.
# Every step runs (one failure does not hide the others); one JSON line per step; exit 1 if any failed.
# A preview visit is judged by its FIRST request to each address: retries never turn a failure into a pass, they only
# add "ok after N s" to it and set "recovered" (what the public status page reads). A failed step carries the
# evidence of its failed requests (probe_http.py).
#   RUN_A / RUN_B        command prefix that runs its trailing arguments on A / B as the machine's pb user,
#                        e.g. 'sudo -n docker exec -i -u pbt -e HOME=/home/pbt pb-canary-a' (required)
#   CANARY_A / CANARY_B  machine names (required)
#   CANARY_TUNNEL_URL    stable endpoint of the canary tunnel to A's origin (required)
#   CANARY_PORT          origin port on A serving ~/canary-www (default 18099)
#   PB                   pb path on the machines (default .local/bin/pb, relative to the user's home)
#   PROBE_STEP_TIMEOUT   seconds per step (default 45)
#   PROBE_STEPS          only these steps, space separated (default: all); staging has no edge, so it runs
#                        exec_a_to_b exec_b_to_a ssh_a_to_b (deploy/staging-canary.sh)
#   CANARY_ENV_NAME/_VALUE  one managed ENV value set once for the pair's workspace (fixture); the env_exec step needs both
#   CANARY_TEAM / CANARY_TEAM_MACHINE  a team the canary account owns and a machine the team owns with an exact exec
#                        grant to that account (fixture); when set, team_exec runs A -> that machine in the team workspace
#   ssh_b_to_a send_b_to_a env_b_to_a api_auth_b  (opt-in; exec_b_to_a always runs) the same actions driven from B, for the vantage point that hosts B
#                        (tools/probe/status_run.py). Across regions the canary machines form a ring (anvit b -> eu -> us -> b): every node runs
#                        B -> "A" with CANARY_B its own machine and CANARY_A the NEXT machine in the ring (tools/probe/anvit/README.md)
#   Every send removes what it delivered from the receiver's Inbox (~/Paperboat) and any canary marker file there older than 5 minutes
#   (a run killed halfway leaves one); only names of the form canary-<digits>-<digits>.txt are ever removed
#   CANARY_EDGES         every managed edge address (space separated); each must serve the canary tunnel
#                        directly, so an edge that dropped out of DNS or was null-routed still fails a step.
#                        The preview step also fetches that run's own new preview through each address and reports
#                        one step per address, edge_<address> (a fixed preview URL would make one lost preview read as every edge down).
#                        Then it holds one WebSocket per address to the echo on that preview's origin (ws_origin.py): a
#                        message every 10 s for 90 s, one step per address, ws_<address>; any drop or missed echo fails it,
#                        with no reconnect (probe_ws.py; CANARY_WS_HOLD, CANARY_WS_INTERVAL, CANARY_WS_ECHO_TIMEOUT).
#                        The holds run while the other steps do, so they are reported last and the preview is stopped after them
#   CANARY_SELF_EDGE     this host's own edge address: left out of every DNS address list (a host cannot fetch its own public edge address: the edge answers
#                        503), the ring covers it from the previous node
#   console_reads        every GET behind the console's dashboard, from A with A's sign-in, 5 s each (console_reads.py)
#   PREVIEW_ON           A (default) or B: the machine that serves the origin, makes the preview, reads the console and runs team_exec (a node's controller has only B:
#                        its own machine); each preview gets its own short-lived origin
set -uo pipefail
a=${CANARY_A:?} b=${CANARY_B:?} tunnel=${CANARY_TUNNEL_URL:-} port=${CANARY_PORT:-18099}
pb=${PB:-.local/bin/pb} limit=${PROBE_STEP_TIMEOUT:-45}
: "${RUN_A:?}" "${RUN_B:?}"
here=$(cd "$(dirname "$0")" && pwd)
ws_hold=${CANARY_WS_HOLD:-90}
declare -A ws_pid # edge address -> its WebSocket hold's process; unset when none was started
tmp=$(mktemp -d); trap 'kill ${ws_pid[@]-} 2>/dev/null; rm -rf "$tmp"' EXIT
marker="canary-$(date +%s)-$$"
failed=0
# Cleanup of the receiver's Inbox, run on the receiving machine (directly, or by the sender through pb exec).
# shortcut: assumes the default Inbox under ~/Paperboat (Linux canary machines), upgrade when a canary machine runs elsewhere
sweep='find "$HOME/Paperboat" -type f -name "'$marker'.txt" -delete; find "$HOME/Paperboat" -type f -name "canary-[0-9]*-[0-9]*.txt" -mmin +5 -delete'
# The pair each step tests, named in its error: with a ring the same step name tests a different pair on every vantage point.
declare -A pair=([exec_a_to_b]="$a -> $b" [ssh_a_to_b]="$a -> $b" [send_a_to_b]="$a -> $b" [env_exec]="$a -> $b" [api_auth_a]="$a -> $b"
  [exec_b_to_a]="$b -> $a" [ssh_b_to_a]="$b -> $a" [send_b_to_a]="$b -> $a" [env_b_to_a]="$b -> $a" [api_auth_b]="$b -> $a")

# on A|B <script>: runs the script on that machine under a remote timeout (local timeout as the backstop).
on() { local run=$RUN_A; [ "$1" = B ] && run=$RUN_B; printf 'cd; %s\n' "$2" | timeout $((limit + 10)) $run timeout "$limit" sh -s; }

wanted() { [ -z "${PROBE_STEPS:-}" ] || [[ " $PROBE_STEPS " == *" $1 "* ]]; }
step() { # name function: the function's stdout/stderr land in $tmp/out, $tmp/err
  local name=$1 start=$SECONDS; shift
  wanted "$name" || return 0
  local rc=0
  rm -f "$tmp/evidence" "$tmp/recovered"
  "$@" >"$tmp/out" 2>"$tmp/err" || rc=$?
  if [ $rc = 0 ]; then
    printf '{"step":"%s","ok":true,"seconds":%d}\n' "$name" $((SECONDS - start))
  else
    failed=1
    [ -s "$tmp/err" ] || echo "exit $rc with no output (a killed command, or a silent failure)" >"$tmp/err"
    [ -z "${pair[$name]:-}" ] || { { printf '%s: ' "${pair[$name]}"; cat "$tmp/err"; } >"$tmp/err.named" && mv "$tmp/err.named" "$tmp/err"; }
    local recovered=0; [ ! -e "$tmp/recovered" ] || recovered=1
    python3 "$here/probe_http.py" failed "$name" $((SECONDS - start)) "$tmp/err" "$tmp/evidence" "$recovered" ||
      printf '{"step":"%s","ok":false,"seconds":%d,"error":"the failure could not be recorded"}\n' "$name" $((SECONDS - start))
  fi
}
want() { grep -qxF "$marker" "$tmp/got" || { echo "expected the run marker, got: $(head -c 120 "$tmp/got")" >&2; return 1; }; }
# describe EVIDENCE_FILE: one line for the error text, from the request's evidence.
describe() {
  python3 -c 'import json,sys
e=json.loads(open(sys.argv[1]).read())
detail=e["curl_error"] or " ".join(e["body"].split())
print("edge %s: %s%s%s" % (e["edge"], e["result"], " ref=" + e["reference"] if e["reference"] else "", " " + detail[:120] if detail else ""))' "$1" 2>/dev/null ||
    echo "the request left no evidence"
}
fetch_via() { # ip url [evidence file]: this one edge address must serve the run marker; a failure appends its evidence
  local one="$tmp/one.$BASHPID"
  python3 "$here/probe_http.py" fetch "$1" "$2" "$marker" >"$one" && return 0
  cat "$one" >>"${3:-$tmp/evidence}"
  echo "edge $1: $(describe "$one" | sed "s/^edge [^ ]* //")" >&2; return 1
}
addresses() { local host=${1#*://}; host=${host%%/*}; host=${host%%:*}; getent ahostsv4 "$host" | awk '{print $1}' | sort -u | { grep -vxF "${CANARY_SELF_EDGE:-none}" || true; }; }
fetch_all() { # url: every edge address in DNS must serve the run marker (DNS alone would test one at random)
  local ip bad= ips; ips=$(addresses "$1")
  [ -n "$ips" ] || { echo "no address for ${1#*://}" >&2; return 1; }
  for ip in $ips; do bad="$bad $(fetch_via "$ip" "$1" 2>&1)"; done
  [ -z "${bad// /}" ] || { echo "$bad" >&2; return 1; }
}

origin() { on "${PREVIEW_ON:-A}" "mkdir -p canary-www && echo $marker >canary-www/index.html && curl -fsS --max-time 5 http://127.0.0.1:$port/" >"$tmp/got" && want; }
exec_ab() { on A "$pb exec $b -- echo $marker" >"$tmp/got" && want; }
exec_ba() { on B "$pb exec $a -- echo $marker" >"$tmp/got" && want; }
env_from() { # FROM TO: machine FROM runs a command on TO: the managed ENV value must arrive (never printed)
  [ -n "${CANARY_ENV_NAME:-}" ] && [ -n "${CANARY_ENV_VALUE:-}" ] || { echo "CANARY_ENV_NAME and CANARY_ENV_VALUE are not set" >&2; return 1; }
  on "$1" "$pb exec $2 -- printenv $CANARY_ENV_NAME" >"$tmp/got" 2>"$tmp/execerr" || { tail -c 200 "$tmp/execerr" >&2; return 1; }
  [ "$(cat "$tmp/got")" = "$CANARY_ENV_VALUE" ] || { echo "$CANARY_ENV_NAME did not arrive on $2" >&2; tail -c 200 "$tmp/execerr" >&2; return 1; }
}
env_exec() { env_from A "$b"; }
env_ba() { env_from B "$a"; }
team_exec() { on "${PREVIEW_ON:-A}" "$pb --workspace ${CANARY_TEAM:?} exec $CANARY_TEAM_MACHINE -- echo $marker" >"$tmp/got" && want; }
ssh_ab() { on A "$pb ssh $b -- echo $marker" >"$tmp/got" && want; }
send_dir() { # FROM TO: FROM sends a file to machine TO, which finds it in its Inbox with the marker inside, then removes it
  local from=$1 to=$2 fromname=$3 toname=$4
  on "$from" "echo $marker >/tmp/$marker.txt && $pb send /tmp/$marker.txt --to $toname >/dev/null; rc=\$?; rm -f /tmp/$marker.txt; exit \$rc" &&
    on "$to" "i=\$($pb inbox path --json | python3 -c 'import json,sys;d=json.load(sys.stdin);print(d.get(\"data\",d)[\"path\"])') || exit 1
for _ in \$(seq 20); do f=\$(find \"\$i\" -name '$marker.txt' -print -quit); [ -n \"\$f\" ] && break; sleep 1; done
[ -n \"\$f\" ] || { echo 'file not in the Inbox after 20 s' >&2; exit 1; }
cat \"\$f\"; $sweep" >"$tmp/got" && want
}
send_ab() { send_dir A B "$a" "$b"; }
send_ba() { # B sends a file to A and A's daemon must acknowledge delivery; the host that runs B has no access to A's Inbox, so B removes the file through pb exec
  on B "echo $marker >/tmp/$marker.txt && $pb send /tmp/$marker.txt --to $a; rc=\$?; rm -f /tmp/$marker.txt; exit \$rc" >"$tmp/got" 2>&1 && grep -q "delivered to" "$tmp/got" ||
    { echo "no delivery acknowledgement from $a: $(tail -c 150 "$tmp/got")" >&2; return 1; }
  on B "$pb exec $a -- sh -c '$sweep'" >"$tmp/got" 2>&1 || { echo "could not remove the delivered file from $a's Inbox: $(tail -c 150 "$tmp/got")" >&2; return 1; }
}
ssh_ba() { on B "$pb ssh $a -- echo $marker" >"$tmp/got" && want; }
api_auth() { # X peer: an authenticated read of the account's machines from machine X must list the other canary machine
  on "$1" "$pb machine list --json" >"$tmp/got" 2>"$tmp/execerr" || { tail -c 200 "$tmp/execerr" >&2; return 1; }
  grep -qF "$2" "$tmp/got" || { echo "machine list does not show $2" >&2; return 1; }
}
console_reads() { # the reads behind the console's dashboard, with the sign-in of A (PREVIEW_ON); the pb call first renews an expiring token
  on "${PREVIEW_ON:-A}" "$pb machine list --json </dev/null >/dev/null || exit 1
python3 - <<'CONSOLE_READS'
$(cat "$here/console_reads.py")
CONSOLE_READS"
}
declare -A edge_err edge_ok_late # edge address -> what failed on its first visit ("" when it passed), and whether a retry passed; unset when no preview was made
now_us() { echo "${EPOCHREALTIME/[.,]/}"; }
since() { local ms=$((($(now_us) - $1) / 1000)); printf '%d.%d s' $((ms / 1000)) $((ms % 1000 / 100)); }
# visit URL: every address in DNS and every managed edge gets exactly one first request, all at once; the failed ones
# are retried every 2 s for up to 20 s. The first request alone decides pass or fail. Returns non-zero when any DNS
# address (or DNS itself) failed first; $tmp/recovered says all of them served in the end.
visit() {
  local url=$1 start ip round=1 dns= all pids deadline=$((SECONDS + 20))
  local -A first=() done_after=() last=()
  start=$(now_us)
  local no_dns=
  dns=$(addresses "$url"); [ -n "$dns" ] || no_dns=1
  while :; do
    all=$(printf '%s\n' $dns ${CANARY_EDGES:-} | sort -u)
    pids=()
    local tried=()
    for ip in $all; do
      [ -z "${done_after[$ip]:-}" ] || continue
      rm -f "$tmp/try.$ip"
      fetch_via "$ip" "$url" "$tmp/try.$ip" 2>/dev/null & pids+=($!); tried+=("$ip")
    done
    local i
    for i in "${!tried[@]}"; do
      ip=${tried[$i]}
      if wait "${pids[$i]}"; then
        done_after[$ip]=$(since "$start")
        [ -n "${first[$ip]+set}" ] || first[$ip]=
      else
        cat "$tmp/try.$ip" >>"$tmp/ev.$ip" 2>/dev/null
        last[$ip]=$(describe "$tmp/try.$ip")
        [ -n "${first[$ip]+set}" ] || first[$ip]=${last[$ip]#"edge $ip: "}
      fi
    done
    local pending=
    [ -n "$dns" ] || pending=1
    for ip in $all; do [ -n "${done_after[$ip]:-}" ] || pending=1; done
    { [ -z "$pending" ] || [ $SECONDS -ge $deadline ]; } && break
    sleep 2
    [ -n "$dns" ] || dns=$(addresses "$url")
  done
  # verdict IP: "" when the first request passed, else what it answered and what the retries saw
  verdict() {
    [ -n "${first[$1]}" ] || return 0
    if [ -n "${done_after[$1]:-}" ]; then
      echo "edge $1: first_attempt=${first[$1]}, ok after ${done_after[$1]}"
    else
      echo "edge $1: first_attempt=${first[$1]}, still failing after $(since "$start") (last: ${last[$1]#"edge $1: "})"
    fi
  }
  for ip in ${CANARY_EDGES:-}; do
    edge_err[$ip]=$(verdict "$ip")
    [ -z "${done_after[$ip]:-}" ] || edge_ok_late[$ip]=1
  done
  local bad= served=1
  [ -n "$dns" ] || { served=; echo "no address for ${url#*://}" >&2; }
  if [ -n "$no_dns" ] && [ -n "$dns" ]; then bad="first_attempt=no DNS address, resolved on a retry;"; fi
  for ip in $dns; do
    local line; line=$(verdict "$ip")
    [ -n "${done_after[$ip]:-}" ] || served=
    [ -z "$line" ] || { bad="$bad $line;"; cat "$tmp/ev.$ip" >>"$tmp/evidence" 2>/dev/null; }
  done
  [ -n "$bad" ] || [ -z "$served" ] || return 0
  [ -z "$served" ] || : >"$tmp/recovered"
  [ -z "$bad" ] || echo "$bad" >&2
  return 1
}
preview() { # a new preview of its own origin, fetched from here without credentials (and through each edge address), then stopped
  local side=${PREVIEW_ON:-A} p # its own short-lived origin in a private directory: concurrent probes never share a marker file
  local ip ws_ips= life=90 ttl=2m
  for ip in ${CANARY_EDGES:-}; do ! wanted "ws_$ip" || ws_ips="$ws_ips $ip"; done
  [ -z "$ws_ips" ] || { life=$((${ws_hold%.*} + 150)); ttl=$(((life + 59) / 60))m; } # both outlive the visit and the hold
  # The kernel picks the port (a guessed one can be taken, leaving no origin); the preview is made only once it listens.
  p=$(on "$side" "d=\$(mktemp -d) && mkdir \$d/www && echo $marker >\$d/www/index.html || exit 1
cat >\$d/origin.py <<'WS_ORIGIN'
$(cat "$here/ws_origin.py")
WS_ORIGIN
(setsid sh -c \"timeout $life python3 -u \$d/origin.py \$d/www >\$d/log 2>&1; rm -rf \$d\" >/dev/null 2>&1 &)
for _ in \$(seq 50); do p=\$(sed -n 's/^Serving HTTP on .* port \\([0-9]*\\) .*/\\1/p' \$d/log 2>/dev/null); [ -n \"\$p\" ] && break; sleep 0.1; done
[ -n \"\$p\" ] && echo \$p || { echo \"preview origin did not start: \$(tail -c 200 \$d/log)\" >&2; exit 1; }") || return 1
  on "$side" "$pb preview $p --background --ttl $ttl --json" >"$tmp/preview.json" || { head -c 600 "$tmp/preview.json" >&2; return 1; }
  local id url
  id=$(python3 -c 'import json,sys;d=json.load(open(sys.argv[1]));d=d.get("data",d);print(d["id"])' "$tmp/preview.json") &&
    url=$(python3 -c 'import json,sys;d=json.load(open(sys.argv[1]));d=d.get("data",d);print(d.get("url") or d["endpoint"])' "$tmp/preview.json") ||
    { echo "unexpected preview answer: $(head -c 200 "$tmp/preview.json")" >&2; return 1; }
  local rc=0
  visit "$url" || rc=$?
  # The holds start after the visit, so they cannot be any address's first request.
  for ip in $ws_ips; do
    python3 "$here/probe_ws.py" "$ip" "$url" "$marker" >"$tmp/ws.$ip.ev" 2>"$tmp/ws.$ip.err" & ws_pid[$ip]=$!
  done
  held_side=$side held_id=$id
  [ -n "$ws_ips" ] || preview_stop
  return $rc
}
held_side= held_id= # the preview still to be stopped
preview_stop() {
  [ -z "$held_id" ] || on "$held_side" "$pb preview stop $held_id --json" >/dev/null 2>&1
  held_id=
}
ws_result() {
  wait "${ws_pid[$1]}" && return 0
  cat "$tmp/ws.$1.ev" >>"$tmp/evidence"
  cat "$tmp/ws.$1.err" >&2; return 1
}
edge_result() {
  [ -n "${edge_err[$1]}" ] || return 0
  cat "$tmp/ev.$1" >>"$tmp/evidence" 2>/dev/null
  [ -z "${edge_ok_late[$1]:-}" ] || : >"$tmp/recovered"
  echo "${edge_err[$1]}" >&2; return 1
}
tunnel() { [ -n "$tunnel" ] || { echo 'CANARY_TUNNEL_URL is not set' >&2; return 1; }; fetch_all "$tunnel"; }
edges() { # fetch_all only sees the addresses in DNS; a dead edge leaves DNS within its TTL and would pass
  local ip bad=
  for ip in ${CANARY_EDGES:?}; do bad="$bad $(fetch_via "$ip" "$tunnel" 2>&1)"; done
  [ -z "${bad// /}" ] || { echo "$bad" >&2; return 1; }
}

step origin origin
# Early, so the WebSocket holds it starts overlap the steps below instead of adding to the run.
step preview preview
for ip in ${CANARY_EDGES:-}; do [ -z "${edge_err[$ip]+set}" ] || step "edge_$ip" edge_result "$ip"; done
step exec_a_to_b exec_ab
step exec_b_to_a exec_ba
step ssh_a_to_b ssh_ab
step env_exec env_exec
[ -z "${CANARY_TEAM_MACHINE:-}" ] || step team_exec team_exec
step api_auth_a api_auth A "$b"
step console_reads console_reads
step send_a_to_b send_ab
step tunnel tunnel
[ -z "${CANARY_EDGES:-}" ] || step edges edges
# Steps driven from machine B for a second vantage point (the host that runs B): run only when PROBE_STEPS names them.
optional() { [[ " ${PROBE_STEPS:-} " == *" $1 "* ]] && step "$@"; return 0; }
optional ssh_b_to_a ssh_ba
optional env_b_to_a env_ba
optional send_b_to_a send_ba
optional api_auth_b api_auth B "$a"
for ip in ${CANARY_EDGES:-}; do [ -z "${ws_pid[$ip]+set}" ] || step "ws_$ip" ws_result "$ip"; done
preview_stop
exit $failed
