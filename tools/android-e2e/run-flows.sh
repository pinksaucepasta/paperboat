#!/usr/bin/env bash
# Runs the Maestro flows (tools/android-e2e/flows) on the booted emulator against the stack stack.sh started. It is the
# `script:` of reactivecircus/android-emulator-runner in .github/workflows/mobile.yml (job e2e).
#
# Every flow is its own `maestro test`, run whatever an earlier one did: the exit status is the sum, never a first failure.
# A flow's row (flows.md) combines Maestro's result with a check Maestro cannot make (a file on a machine, the VPN
# interface, the server's answer). Screenshots come from the flows' takeScreenshot, in $OUT/shots.
# Environment: OUT (output directory), APK, MAESTRO_VERSION (printed in the table header).
set -uo pipefail
cd "$(dirname "$0")/../.." || exit 2
root=$PWD
out=${OUT:?}; stack=$out/stack; flows=$root/tools/android-e2e/flows
mkdir -p "$out/shots" "$out/maestro" "$out/logs"
rows=$out/rows.tsv; : >"$rows"
failed=0

# ---------------------------------------------------------------- the stack and the phone
ready=
for _ in $(seq 2700); do
  if [ -s "$stack/ready.json" ]; then ready=1; break; fi
  [ -s "$stack/failed.txt" ] && break
  kill -0 "$(cat "$out/stack.pid" 2>/dev/null)" 2>/dev/null || break
  sleep 1
done
[ -n "$ready" ] || { echo "the stack did not come up"; tail -30 "$out/logs/stack.log"; }
if [ -n "$ready" ] && ! "$root/tools/android-e2e/phone.sh" >"$out/logs/phone-setup.log" 2>&1; then
  echo "the phone could not be set up:"; tail -8 "$out/logs/phone-setup.log"
  echo "the phone could not be set up (phone-setup.log)" >"$stack/failed.txt"; ready=
fi
tail -3 "$out/logs/phone-setup.log" 2>/dev/null
adb logcat -c; adb logcat -v threadtime >"$out/logs/logcat.txt" 2>&1 &
trap 'adb logcat -d -v threadtime >"$out/logs/logcat-full.txt" 2>&1; grep -E "GoLog|flutter|AndroidRuntime|paperboat" "$out/logs/logcat-full.txt" >"$out/logs/logcat-app.txt"; kill %1 2>/dev/null' EXIT

j() { python3 -c 'import json,sys;print(json.load(open(sys.argv[1]))[sys.argv[2]])' "$stack/ready.json" "$1"; }
if [ -n "$ready" ]; then
  host=$(j host); port=$(j port); gateway=$(j gateway); internal=$(j internal)
  ctr_a=$(python3 -c 'import json,sys;print(json.load(open(sys.argv[1]))["containers"]["e2e-a"])' "$stack/ready.json")
  menv=(-e "SERVER_URL=https://$host:$port" -e "SERVER_HOST=$host" -e "INTERNAL=http://$internal"
        -e "SESSION=$(j session)" -e "CSRF=$(j csrf)" -e "ORIGIN=https://$host:$port" -e "LOCAL_DOMAIN=$(j local_domain)")
fi

machine() { docker exec -u pbt -e HOME=/home/pbt -e XDG_RUNTIME_DIR=/run/user/1000 "$ctr_a" "$@"; }

# ---------------------------------------------------------------- checks Maestro cannot make
v_vpn_on()  { adb shell ip -o addr show | grep -o '100\.127\.[0-9.]*' | head -1 | sed 's/^/VPN interface /'; adb shell ip -o addr show | grep -q 100.127.; }
v_vpn_off() { ! adb shell ip -o addr show | grep -q 100.127. && echo "no VPN interface"; }
v_term() { # TAG A B: the command typed in the app's terminal ran on e2e-a
  local want got; want=e2e-$(($2 + $3)); got=$(machine cat "/tmp/e2e-term-$1.txt" 2>&1)
  echo "the file the app's command wrote on the machine holds '$got' (want '$want')"
  [ "$got" = "$want" ]
}
v_send() { # TAG: the file the app sent is in e2e-a's inbox
  local inbox found
  inbox=$(machine /usr/local/bin/pb inbox path | tr -d '\r')
  for _ in $(seq 30); do found=$(machine grep -rlF "android-e2e-$1" "$inbox" 2>/dev/null); [ -n "$found" ] && break; sleep 2; done
  echo "machine inbox $inbox holds the file: ${found:-no}"
  [ -n "$found" ]
}
v_error_page() { grep -ho 'SUPPORT_LOOKUP [^ ]* status [0-9]*' "$out/maestro/09-error-page/maestro.log" | head -1 || echo "no support lookup logged"; }
v_ca() { # the saved CA is a user certificate: through Android's Settings when the flow got that far, else with adb
  local have; have=$(adb shell 'ls /data/misc/user/0/cacerts-added 2>/dev/null' | tr -d '\r')
  if [ -n "$have" ]; then echo "installed through Android's Settings: $have"; return 0; fi
  local pem=$out/logs/paperboat-local-ca.pem digest
  adb pull /sdcard/Download/Paperboat-local-CA.crt "$out/logs/paperboat-local-ca.crt" >/dev/null 2>&1 || { echo "the app saved no Paperboat-local-CA.crt"; return 1; }
  openssl x509 -inform PEM -in "$out/logs/paperboat-local-ca.crt" -out "$pem" 2>/dev/null || openssl x509 -inform DER -in "$out/logs/paperboat-local-ca.crt" -out "$pem" || return 1
  digest=$(openssl x509 -subject_hash_old -noout -in "$pem")
  adb push "$pem" /data/local/tmp/local-ca.pem >/dev/null
  adb shell "mkdir -p /data/misc/user/0/cacerts-added && cp /data/local/tmp/local-ca.pem /data/misc/user/0/cacerts-added/$digest.0 && chown -R system:system /data/misc/user/0/cacerts-added && chmod 644 /data/misc/user/0/cacerts-added/$digest.0 && restorecon -R /data/misc/user/0/cacerts-added"
  echo "emulator shortcut: Android's Settings did not install it, so adb put it in the user store ($digest.0)"
}
pin_on() { adb shell locksettings set-pin 1234 >/dev/null 2>&1; echo "screen lock PIN set for the certificate install"; }
pin_off() { adb shell locksettings clear --old 1234 >/dev/null 2>&1; adb shell wm dismiss-keyguard; adb shell input keyevent 82; }
prep_file() { # TAG: the file the picker will list
  printf 'android-e2e-%s-%s' "$1" "$(date +%s)" >"$out/logs/e2e-send-$1.txt"
  adb push "$out/logs/e2e-send-$1.txt" "/sdcard/Download/e2e-send-$1.txt" >/dev/null
  adb shell am broadcast -a android.intent.action.MEDIA_SCANNER_SCAN_FILE -d "file:///sdcard/Download/e2e-send-$1.txt" >/dev/null
}
app_id() { # the signed-in app device's session id (no pb command lists apps): pb send takes it as --to
  docker exec android-e2e-pg psql -U postgres -d e2e_test -Atc "SELECT id FROM paperboat.cli_client_sessions WHERE device_type='app' AND state='active' AND revoked_at IS NULL AND user_machine_id IS NULL AND recipe_id IS NULL AND api_token_id IS NULL ORDER BY last_used_at DESC NULLS LAST LIMIT 1" | tr -d '\r'
}
send_to_app() { # a file from e2e-a to the app, in the background: the app collects it while it is open
  local id; id=$(app_id)
  [ -n "$id" ] || { echo "no app device is signed in on the server"; return 1; }
  machine bash -c "printf 'android-e2e-recv-%s' $(date +%s) >/home/pbt/e2e-recv.txt" || return 1
  : >"$out/logs/send-to-app.log"
  (timeout 280 docker exec -u pbt -e HOME=/home/pbt -e XDG_RUNTIME_DIR=/run/user/1000 "$ctr_a" /usr/local/bin/pb send /home/pbt/e2e-recv.txt --to "$id" >"$out/logs/send-to-app.log" 2>&1 </dev/null &)
  echo "e2e-a sends e2e-recv.txt to app $id"
}
v_recv() { # pb send returns once the app has collected the file
  for _ in $(seq 60); do grep -q 'delivered to' "$out/logs/send-to-app.log" && break; sleep 2; done
  echo "pb send says: $(tr '\n' ' ' <"$out/logs/send-to-app.log" | cut -c1-200)"
  grep -q 'delivered to' "$out/logs/send-to-app.log"
}
put_in_inbox() { # a 3 MB file from e2e-b to e2e-a's inbox (pb send); a plain copy when the send does not finish in time
  local ctr_b name sha; ctr_b=$(python3 -c 'import json,sys;print(json.load(open(sys.argv[1]))["containers"]["e2e-b"])' "$stack/ready.json")
  name=e2e-inbox-$(date +%s).bin
  docker exec -u pbt "$ctr_b" bash -c "head -c 3M /dev/urandom >/home/pbt/$name" || return 1
  sha=$(docker exec -u pbt "$ctr_b" sha256sum "/home/pbt/$name" | cut -d' ' -f1)
  printf '%s\n' "$name" >"$out/logs/inbox-e.name"; printf '%s\n' "$sha" >"$out/logs/inbox-e.sha"
  (timeout 120 docker exec -u pbt -e HOME=/home/pbt -e XDG_RUNTIME_DIR=/run/user/1000 "$ctr_b" /usr/local/bin/pb send "/home/pbt/$name" --to e2e-a >"$out/logs/inbox-e-send.log" 2>&1 </dev/null &)
  local inbox; inbox=$(machine /usr/local/bin/pb inbox path | tr -d '\r')
  for _ in $(seq 45); do machine test -s "$inbox/$name" && { echo "e2e-b sent $name to e2e-a's inbox (pb send)"; return 0; }; sleep 2; done
  docker exec -u pbt "$ctr_b" cat "/home/pbt/$name" | machine bash -c "cat >'$inbox/$name'" && echo "pb send did not finish in 90 s ($(tr '\n' ' ' <"$out/logs/inbox-e-send.log" | cut -c1-120)); the file was copied into e2e-a's inbox"
}
v_inbox_dl() { # the downloaded file in the phone's own Inbox has the sha256 of the file in e2e-a's inbox
  local f= got= name sha; name=$(cat "$out/logs/inbox-e.name"); sha=$(cat "$out/logs/inbox-e.sha")
  for _ in $(seq 20); do
    f=$(adb shell "find /data/user/0/cloud.paperboat.app/files/Inbox -type f -name '${name%.bin}*'" | tr -d '\r' | head -1)
    [ -n "$f" ] && { got=$(adb shell "sha256sum '$f'" | cut -d' ' -f1); break; }; sleep 3
  done
  echo "phone Inbox ${f:-has no $name}: sha256 ${got:0:12} want ${sha:0:12}"
  [ -n "$got" ] && [ "$got" = "$sha" ]
}
serve_http() { # e2e-a answers on its port 80 (root: a port under 1024), the default front desk a bare address falls back to
  docker exec -u root "$ctr_a" bash -c 'mkdir -p /tmp/80 && printf %s e2e-a-http >/tmp/80/index.html && cd /tmp/80 && (setsid python3 -m http.server 80 --bind 127.0.0.1 >/dev/null 2>&1 & echo $! >/tmp/80/pid)' || return 1
  for _ in $(seq 30); do # the machine announces a new listener within one fast scan (about 2 s)
    [ -n "$(docker exec android-e2e-pg psql -U postgres -d e2e_test -Atc "SELECT 1 FROM paperboat.machine_service_snapshots s JOIN paperboat.user_machines m ON m.id=s.machine_id AND s.installation_generation=m.installation_generation WHERE m.alias='e2e-a' AND s.services::jsonb @> '[{\"port\":80}]'::jsonb" | tr -d '\r')" ] && { echo "e2e-a serves e2e-a-http on 127.0.0.1:80 (announced)"; return 0; }
    sleep 1
  done
  echo "e2e-a did not announce port 80 within 30 s"; return 1
}
stop_http() { docker exec -u root "$ctr_a" bash -c 'kill "$(cat /tmp/80/pid)"; rm -rf /tmp/80' >/dev/null 2>&1; } # later flows see no port 80
stop_edge() { # the e2e edge (supervisor, edge and relay) ends; the gateway's 443 must refuse
  local pid; pid=$(j edge_pid)
  kill -TERM "$pid" 2>/dev/null
  for _ in $(seq 30); do kill -0 "$pid" 2>/dev/null || break; sleep 2; done
  kill -KILL "$pid" 2>/dev/null; pkill -f 'paperboat-edge|paperboat-relay'; sleep 3
  if (exec 3<>"/dev/tcp/$gateway/443") 2>/dev/null; then echo "the edge still answers on $gateway:443"; return 1; fi
  echo "the edge is stopped: $gateway:443 refuses connections"
}

# ---------------------------------------------------------------- the table
# Written after every row, so a run that is cancelled or times out still leaves the rows it finished.
table() {
  {
    echo "Android end to end on SHA ${GITHUB_SHA:-$(git rev-parse HEAD)}"
    echo
    echo "Chrome: $(adb shell dumpsys package com.android.chrome | sed -n 's/.*versionName=//p' | head -1 | tr -d '\r'); Maestro ${MAESTRO_VERSION:-?}; Android 15 (API 35, google_apis x86_64) emulator."
    echo "Chrome's local-network prompt (\"Connect to nearby devices?\" > Continue > Allow) is Android 17's per-app gate: android-35 emulator: no prompt (expected); Android 17 behaviour is real-phone only. Rows 3, 4 and 5b show what Chrome showed."
    echo
    echo "| # | flow | result | screenshot | evidence |"
    echo "|---|---|---|---|---|"
    awk -F'\t' '{gsub(/\|/, "/", $5); printf "| %s | %s | %s | %s | %s |\n", $1, $2, $3, ($4 == "" ? "" : "shots/" $4), substr($5, 1, 500)}' "$rows"
  } >"$out/flows.md"
}

row() { # ID NAME STATUS SHOT EVIDENCE: a row that is not one maestro run (the reconnect matrix)
  [ "$3" = PASS ] || failed=1
  printf '%s\t%s\t%s\t%s\t%s\n' "$1" "$2" "$3" "$4" "$5" >>"$rows"
  echo "[$3] $1 $2: $5"
  table
}

# ---------------------------------------------------------------- running a flow
extra=()
flow() { # ID NAME FILE [CHECK ARGS...]: one row; PRE=function runs before, CHECK is a function above
  local id=$1 name=$2 file=$3 check=${4:-}; shift 3; [ $# -gt 0 ] && shift
  local dir=$out/maestro/$id-$name status=PASS ev="" offset line
  mkdir -p "$dir"
  offset=$(stat -c %s "$out/logs/logcat.txt" 2>/dev/null || echo 0)
  if [ -z "$ready" ]; then
    status=FAIL; ev="$(cat "$stack/failed.txt" 2>/dev/null || echo 'the stack did not come up in time')"
  else
    if [ -n "${PRE:-}" ]; then ev=$($PRE 2>&1) || status=FAIL; fi
    maestro test "${menv[@]}" "${extra[@]}" --test-output-dir "$dir" "$flows/$file" >"$dir/maestro.log" 2>&1 || {
      status=FAIL; line=$(grep -E '❌|Assertion|not found|Failed|Error|FAILED|Invalid' "$dir/maestro.log" | head -2 | tr '\n' ' ' | cut -c1-260); ev="$ev; maestro: ${line:-see maestro.log}"; }
    # Maestro 2.14 saves a flow's takeScreenshot (a bare name) under its own output folder; step-* are its failure shots
    find "$dir" -path '*/screenshots/*.png' ! -name 'step-*' -exec cp {} "$out/shots/" \; 2>/dev/null
    if [ -n "$check" ]; then
      line=$($check "$@" 2>&1); [ $? = 0 ] || status=FAIL
      ev="$ev; $(echo "$line" | tr '\n' ' ')"
    fi
  fi
  tail -c +"$((offset + 1))" "$out/logs/logcat.txt" 2>/dev/null | grep -E 'GoLog|flutter|AndroidRuntime|paperboat|FATAL' | tail -80 >"$out/logs/$id-$name.log"
  grep -qE 'FATAL EXCEPTION|Fatal signal' "$out/logs/$id-$name.log" && ev="$ev; logcat shows a crash"
  [ "$status" = PASS ] || failed=1
  printf '%s\t%s\t%s\t%s\t%s\n' "$id" "$name" "$status" "$(cd "$out/shots" && ls "$id"-*.png "${id#S-}"-*.png 2>/dev/null | head -1)" "${ev#; }" >>"$rows"
  echo "[$status] $id $name: ${ev#; }"
  table
}
quiet() { # a helper flow (sign in again, a mode, sign out): no row
  [ -n "$ready" ] && maestro test "${menv[@]}" "${extra[@]}" --test-output-dir "$out/maestro/helper-${1%.yaml}" "$flows/$1" >"$out/maestro/helper-${1%.yaml}.log" 2>&1
  return 0
}

source "$root/tools/android-e2e/reconnect.sh"

# ---------------------------------------------------------------- the flows
extra=()
flow 01 sign-in 01-sign-in.yaml
flow 02 vpn-on 02-vpn-on.yaml v_vpn_on
flow 02b vpn-notification 02b-vpn-notification.yaml
flow 02c vpn-notification-disconnect 02c-vpn-notification-disconnect.yaml
flow 02d vpn-notification-opens-app 02d-vpn-notification-opens-app.yaml
flow 02e vpn-tile 02e-vpn-tile.yaml
flow 03 gateway-page 03-gateway-page.yaml
flow 04 machine-ports 04-machine-ports.yaml
PRE=serve_http flow 04b bare-address 04b-bare-address.yaml; stop_http
PRE=pin_on flow 05 ca-install 05-ca-and-https.yaml v_ca; pin_off
flow 05b https-name 05b-https-name.yaml
flow 06 terminal 06-terminal.yaml v_term 06 1234 4321
prep_file 07;  flow 07 file-send 07-file-send.yaml v_send 07
flow 08 machine-details 08-machine-details.yaml
flow 08b machine-page-no-terminal 08b-machine-page.yaml
flow 09 error-page 09-error-page.yaml v_error_page
flow 12 drawer 12-drawer.yaml
PRE=send_to_app flow 13 file-receive 13-file-receive.yaml v_recv
[ -z "$ready" ] || put_in_inbox >"$out/logs/inbox-e-put.log" 2>&1
extra=(-e "FILE=$(cat "$out/logs/inbox-e.name" 2>/dev/null)")
PRE="cat $out/logs/inbox-e-put.log" flow 13b machine-inbox-download 13b-machine-inbox-download.yaml v_inbox_dl
extra=()
reconnect_matrix
prep_file 10b
flow 10a vpn-off-terminal 10a-vpn-off-terminal.yaml v_term 10a 2000 3456
flow 10b vpn-off-file-send 10b-vpn-off-file-send.yaml v_send 10b

# Screenshots of every screen: light, dark, then the wallpaper's colours; each mode signs out and shows the signed-out screens
first=1
for mode in light dark wallpaper; do
  [ -n "$first" ] || quiet 01-sign-in.yaml
  first=
  extra=(-e "MODE=$mode")
  quiet "mode-$mode.yaml"
  flow "S-$mode" "screens-$mode" screens.yaml
  flow "S-$mode-search" "search-$mode" 14-search.yaml
  quiet sign-out.yaml
done
extra=()

quiet 01-sign-in.yaml
prep_file 11b
PRE=stop_edge flow 11a edge-stopped-terminal 11a-edge-stopped-terminal.yaml v_term 11a 3000 4567
PRE=stop_edge flow 11b edge-stopped-file-send 11b-edge-stopped-file-send.yaml v_send 11b

table
cat "$out/flows.md"
[ -z "${GITHUB_STEP_SUMMARY:-}" ] || cat "$out/flows.md" >>"$GITHUB_STEP_SUMMARY"
exit "$failed"
