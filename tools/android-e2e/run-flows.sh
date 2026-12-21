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
  ctr_b=$(python3 -c 'import json,sys;print(json.load(open(sys.argv[1]))["containers"]["e2e-b"])' "$stack/ready.json")
  menv=(-e "SESSION2=$(j session)-2" -e "CSRF2=$(j csrf)-2" -e "SERVER_URL=https://$host:$port" -e "SERVER_HOST=$host" -e "INTERNAL=http://$internal"
        -e "SESSION=$(j session)" -e "CSRF=$(j csrf)" -e "ORIGIN=https://$host:$port" -e "LOCAL_DOMAIN=$(j local_domain)")
fi

machine() { docker exec -u pbt -e HOME=/home/pbt -e XDG_RUNTIME_DIR=/run/user/1000 "$ctr_a" "$@"; }
machine_b() { docker exec -u pbt -e HOME=/home/pbt -e XDG_RUNTIME_DIR=/run/user/1000 "$ctr_b" "$@"; }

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
v_drawer_band() { # the status-bar strip of the drawer is one colour at the top, scrolled and back
  python3 "$root/tools/android-e2e/drawer-band.py" "$out/shots/12b-drawer-top.png" "$out/shots/12b-drawer-scrolled.png" "$out/shots/12b-drawer-back.png"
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
    adb shell cmd statusbar collapse >/dev/null 2>&1 # a failed flow can leave the shade open
    if [ -n "${PRE:-}" ]; then ev=$($PRE 2>&1) || status=FAIL; fi
    maestro test "${menv[@]}" "${extra[@]}" --test-output-dir "$dir" "$flows/$file" >"$dir/maestro.log" 2>&1 || {
      status=FAIL; line=$(grep -E '❌|Assertion|not found|Failed|Error|FAILED|Invalid' "$dir/maestro.log" | head -2 | tr '\n' ' ' | cut -c1-260); ev="$ev; maestro: ${line:-see maestro.log}"; }
    # Maestro 2.14 saves a flow's takeScreenshot (a bare name) under its own output folder; step-* are its failure shots
    find "$dir" -path '*/takeScreenshot/*.png' -exec cp {} "$out/shots/" \; 2>/dev/null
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

# ---------------------------------------------------------------- the app-polish rows (15-24): several runs and adb steps each
top_activity() { adb shell dumpsys activity activities 2>/dev/null | grep -E 'topResumedActivity|ResumedActivity:' | head -2 | sed 's/^ *//' | cut -c1-180 | tr '\n' ' '; }
shotpy() { python3 -I "$root/tools/android-e2e/shot.py" "$@"; }
approve_code() { # SESSION CSRF: the code on the screen (Flutter merges it into the card's hint) approved as that console session
  local code http
  maestro hierarchy >"$out/logs/code-screen.json" 2>"$out/logs/code-screen.err" # uiautomator's dump has no hint text, Maestro's tree does
  code=$(python3 -I -c 'import re,sys;m=re.search(r"Sign-in code ([A-Z0-9][A-Z0-9 -]*[A-Z0-9])", open(sys.argv[1]).read());print(re.sub(r"\s+","",m.group(1)) if m else "")' "$out/logs/code-screen.json")
  [ -n "$code" ] || { echo "the sign-in code is not on the screen (code-screen.json)"; return 1; }
  http=$(curl -sS --max-time 30 -o "$out/logs/approve.txt" -w '%{http_code}' -X POST "http://$internal/v1/auth/device/requests/$code/approve" \
    -H "Cookie: __Host-pb-session=$1; __Host-pb-csrf=$2" -H "X-CSRF-Token: $2" -H "Origin: https://$host:$port")
  echo "approved sign-in code $code: status $http"
  [ "$http" -lt 300 ]
}
sign_in() { # the app signed in as the seeded account (a fresh install): its screens as steps of the current row
  mf 01a-sign-in-start.yaml || return 1
  approve_code "$(j session)" "$(j csrf)" || return 1
  mf 01b-sign-in-done.yaml
}
sign_in_quiet() { cur=helper-sign-in; sign_in >"$out/maestro/helper-sign-in.log" 2>&1; return 0; }
mf() { # FILE [KEY=VAL...]: one maestro run inside a crow row; prints why it failed, returns its status
  local file=$1; shift; local args=() kv dir st
  for kv in "$@"; do args+=(-e "$kv"); done
  dir=$out/maestro/$cur/${file%.yaml}; mkdir -p "$dir"
  adb shell cmd statusbar collapse >/dev/null 2>&1
  maestro test "${menv[@]}" "${args[@]}" --test-output-dir "$dir" "$flows/$file" >"$dir.log" 2>&1; st=$?
  find "$dir" -path '*/takeScreenshot/*.png' -exec cp {} "$out/shots/" \; 2>/dev/null
  [ $st = 0 ] || echo "maestro ${file%.yaml} failed: $(grep -E '❌|Assertion|not found|Failed|Error|FAILED|Invalid' "$dir.log" | head -2 | tr '\n' ' ' | cut -c1-220)"
  return $st
}
crow() { # ID NAME FUNCTION: a row whose FUNCTION prints the evidence and returns the result
  local id=$1 name=$2 fn=$3 status=PASS ev offset
  if [ -z "$ready" ]; then row "$id" "$name" FAIL "" "$(cat "$stack/failed.txt" 2>/dev/null || echo 'the stack did not come up in time')"; return; fi
  cur=$id-$name; offset=$(stat -c %s "$out/logs/logcat.txt" 2>/dev/null || echo 0)
  ev=$($fn 2>&1) || status=FAIL
  tail -c +"$((offset + 1))" "$out/logs/logcat.txt" 2>/dev/null | grep -E 'GoLog|flutter|AndroidRuntime|paperboat|FATAL' | tail -80 >"$out/logs/$id-$name.log"
  grep -qE 'FATAL EXCEPTION|Fatal signal' "$out/logs/$id-$name.log" && ev="$ev; logcat shows a crash"
  [ "$status" = PASS ] || failed=1
  printf '%s\t%s\t%s\t%s\t%s\n' "$id" "$name" "$status" "$(cd "$out/shots" && ls "$id"-*.png 2>/dev/null | head -1)" "$(echo "$ev" | tr '\n' ' ')" >>"$rows"
  echo "[$status] $id $name: $ev"
  table
}

r_dns() { # 15: the banner with the VPN off and on, its button opens Android's settings, and it goes when Private DNS is off
  local bad=0 top
  v_vpn_off >/dev/null || mf _vpn-off.yaml || bad=1
  adb shell settings put global private_dns_mode hostname; adb shell settings put global private_dns_specifier dns.example.test
  echo "settings: private_dns_mode=$(adb shell settings get global private_dns_mode | tr -d '\r') private_dns_specifier=$(adb shell settings get global private_dns_specifier | tr -d '\r')"
  mf 15a-private-dns-banner.yaml STATE=vpn-off || { bad=1; echo "Android's own view: $(adb shell dumpsys connectivity | grep -iE 'privateDns' | head -3 | tr -s ' ' | tr '\n' ' ')"; }
  mf _vpn-on.yaml || bad=1
  mf 15a-private-dns-banner.yaml STATE=vpn-on || { bad=1; echo "Android's own view (VPN on): $(adb shell dumpsys connectivity | grep -iE 'privateDns' | head -3 | tr -s ' ' | tr '\n' ' ')"; }
  mf 15b-private-dns-open-settings.yaml || bad=1
  sleep 3; top=$(top_activity); echo "after Open network settings, resumed: $top"
  echo "$top" | grep -qi 'settings' || { bad=1; echo "Android's settings is not in front"; }
  adb shell settings put global private_dns_mode off
  mf 15c-private-dns-gone.yaml || bad=1
  echo "banner gone with private_dns_mode=$(adb shell settings get global private_dns_mode | tr -d '\r')"
  mf _vpn-off.yaml || bad=1
  return $bad
}
fw_block()   { sudo iptables -I INPUT -p tcp --dport "$port" -j REJECT --reject-with tcp-reset && echo "iptables rejects tcp/$port, the server's port"; }
fw_unblock() { sudo iptables -D INPUT -p tcp --dport "$port" -j REJECT --reject-with tcp-reset 2>/dev/null && echo "the server is reachable again"; }
r_offline() { # 17: the cache's rows with the server refusing every connection, and Retry after it is back
  local bad=0
  mf 17a-offline-warm.yaml || return 1
  fw_block || return 1
  mf 17b-offline-cached.yaml || bad=1
  fw_unblock
  mf 17c-offline-retry.yaml || bad=1
  return $bad
}
put_txt() { # a small text file in e2e-a's inbox, from e2e-b
  local i inbox found
  machine_b bash -c "printf 'paperboat e2e open me\n' >/home/pbt/e2e-open.txt" || return 1
  for i in $(seq 20); do machine_b /usr/local/bin/pb send /home/pbt/e2e-open.txt --to e2e-a >"$out/logs/put-txt.log" 2>&1 && break; sleep 5; done
  inbox=$(machine /usr/local/bin/pb inbox path | tr -d '\r'); found=$(machine grep -rlF "paperboat e2e open me" "$inbox" 2>/dev/null | head -1)
  echo "e2e-b sent e2e-open.txt; e2e-a's inbox holds it: ${found:-no}"; [ -n "$found" ]
}
r_open() { # 18: a tap on a .txt row downloads it and opens a viewer, or says there is none
  local top
  put_txt || return 1
  mf 18a-file-open.yaml || return 1
  sleep 4; top=$(top_activity)
  if echo "$top" | grep -q 'cloud.paperboat.app'; then
    if mf 18b-no-viewer-message.yaml; then echo "this emulator has no text viewer: the app says 'No app on this device can open this file.' (the correct outcome there); resumed: $top"; return 0; fi
    echo "the app stayed in front and showed no message; resumed: $top"; return 1
  fi
  echo "a viewer opened, resumed: $top"
}
r_share() { # 19: the dialog's URL, the chooser with it, and the link fetched from the runner
  local bad=0 top url h p code
  mf 19-file-share.yaml || return 1
  sleep 2; top=$(top_activity); echo "after Share, resumed: $top"
  echo "$top" | grep -qiE 'Chooser|Resolver' || { bad=1; echo "Android's chooser is not in front"; }
  url=$(grep -ho 'SHARE_URL [^ ]*' "$out/maestro/$cur/19-file-share.log" | head -1 | cut -d' ' -f2)
  [ -n "$url" ] || { echo "the dialog's URL was not read"; return 1; }
  h=$(python3 -I -c 'import sys,urllib.parse as u;print(u.urlparse(sys.argv[1]).hostname)' "$url"); p=$(python3 -I -c 'import sys,urllib.parse as u;print(u.urlparse(sys.argv[1]).port or 443)' "$url")
  adb exec-out screencap -p >"$out/shots/19-chooser-screencap.png"
  command -v tesseract >/dev/null && echo "chooser text mentions the link host '${h%%.*}': $(tesseract "$out/shots/19-chooser-screencap.png" - --psm 6 2>/dev/null | grep -ciF "${h%%.*}") line(s)"
  code=$(curl -sS --max-time 30 --resolve "$h:$p:$gateway" --cacert "$stack/server-roots.pem" -o "$out/logs/share-link-body.txt" -w '%{http_code} %{content_type}' "$url" 2>&1)
  echo "link $h: GET answered '$code'; body starts: $(head -c 80 "$out/logs/share-link-body.txt" 2>/dev/null | tr -d '\n\r')"
  case "$code" in 2*) ;; *) bad=1 ;; esac
  return $bad
}
v_extra_keys() { # 20: a zoomed crop around the "/" and "-" keys, whose swipe-up marks sit in their top-right corners
  local fr
  adb shell uiautomator dump /sdcard/ui.xml >/dev/null 2>&1; adb pull /sdcard/ui.xml "$out/logs/extra-keys-ui.xml" >/dev/null 2>&1
  adb exec-out screencap -p >"$out/shots/20-extra-keys-full.png"
  fr=$(shotpy keys "$out/logs/extra-keys-ui.xml") || { echo "$fr"; return 1; }
  shotpy crop "$out/shots/20-extra-keys-full.png" "$out/shots/20-extra-keys-crop.png" $fr 2
  echo "the crop (region $fr) is for visual review: the marks (~ over /, | over -) in each key's top-right corner, clear of the labels"
}
r_account() { # 21 + 22: the sheet, a second account (usr_e2e2) signed in through it, and back
  local bad=0
  mf _vpn-on.yaml || bad=1
  mf 22a-account-add.yaml || return 1
  approve_code "$(j session)-2" "$(j csrf)-2" || return 1
  mf 22a2-account-second.yaml || return 1
  echo "VPN after switching to the second account: $(v_vpn_on 2>&1 || v_vpn_off 2>&1)"
  v_vpn_off >/dev/null || { bad=1; echo "the VPN interface is still up under the second account"; }
  mf 22b-account-back.yaml || bad=1
  echo "VPN after switching back: $(v_vpn_on 2>&1 || v_vpn_off 2>&1)"
  adb shell ip -o addr show | grep -q 100.127. && mf _vpn-off.yaml
  return $bad
}
v_theme() { # SHOT EXPECTED: the terminal's background in the screenshot
  local got; got=$(shotpy dominant "$out/shots/$1" 0.6 0.25 0.98 0.45)
  echo "$1: background $got (want $2)"
  [ "${got%% *}" = "$2" ]
}
r_theme() { # 23: Dracula, then Automatic in the system's light and dark
  local bad=0 night
  night=$(adb shell cmd uimode night | tr -d '\r' | sed 's/.*: *//'); echo "system night mode at the start: $night"
  mf 23a-theme-pick.yaml TAG=dracula THEME_NAME=Dracula || bad=1
  v_theme 23-dracula-terminal.png '#282a36' || bad=1
  adb shell cmd uimode night no >/dev/null
  mf 23a-theme-pick.yaml TAG=automatic-light THEME_NAME=Automatic || bad=1
  v_theme 23-automatic-light-terminal.png '#ffffff' || bad=1
  adb shell cmd uimode night yes >/dev/null
  mf 23a-theme-pick.yaml TAG=automatic-dark THEME_NAME=Automatic || bad=1
  v_theme 23-automatic-dark-terminal.png '#121212' || bad=1
  adb shell cmd uimode night "${night:-no}" >/dev/null
  return $bad
}
r_details() { # 24: the addresses' tags with the VPN off and on
  local bad=0 text
  mf 24-details-addresses.yaml STATE=vpn-off "HINT=Opens from this phone once the VPN is on" || bad=1
  text=$(tesseract "$out/shots/24-vpn-off-details.png" - --psm 6 2>/dev/null)
  echo "VPN off, screen text: Needs VPN x$(grep -c 'Needs VPN' <<<"$text"), Computer x$(grep -c 'Computer' <<<"$text")"
  grep -q 'Needs VPN' <<<"$text" || bad=1
  mf _vpn-on.yaml || bad=1
  mf 24-details-addresses.yaml STATE=vpn-on "HINT=Opens from this phone" || bad=1
  text=$(tesseract "$out/shots/24-vpn-on-details.png" - --psm 6 2>/dev/null)
  echo "VPN on, screen text: This phone x$(grep -c 'This phone' <<<"$text"), Computer x$(grep -c 'Computer' <<<"$text")"
  grep -q 'This phone' <<<"$text" || bad=1
  mf _vpn-off.yaml || bad=1
  return $bad
}

# ---------------------------------------------------------------- the flows
extra=()
crow 01 sign-in sign_in
flow 02 vpn-on 02-vpn-on.yaml v_vpn_on
flow 02b vpn-notification 02b-vpn-notification.yaml
flow 02c vpn-notification-disconnect 02c-vpn-notification-disconnect.yaml
flow 02d vpn-notification-opens-app 02d-vpn-notification-opens-app.yaml
flow 02e vpn-tile 02e-vpn-tile.yaml
flow 03 gateway-page 03-gateway-page.yaml
flow 04 machine-ports 04-machine-ports.yaml
PRE=pin_on flow 05 ca-install 05-ca-and-https.yaml v_ca; pin_off
flow 05b https-name 05b-https-name.yaml
flow 06 terminal 06-terminal.yaml v_term 06 1234 4321
prep_file 07;  flow 07 file-send 07-file-send.yaml v_send 07
flow 08 machine-details 08-machine-details.yaml
flow 09 error-page 09-error-page.yaml v_error_page
flow 12 drawer 12-drawer.yaml
flow 12b drawer-scroll 12b-drawer-scroll.yaml v_drawer_band
PRE=send_to_app flow 13 file-receive 13-file-receive.yaml v_recv
[ "${E2E_MATRIX:-1}" = 1 ] && reconnect_matrix
prep_file 10b
flow 10a vpn-off-terminal 10a-vpn-off-terminal.yaml v_term 10a 2000 3456
flow 10b vpn-off-file-send 10b-vpn-off-file-send.yaml v_send 10b

# The app-polish batch (items 1-5, 8 and 13 of fix/app-polish); the signed-in app, VPN off, as 10b left it
crow 15 private-dns r_dns
flow 16 nav-cache 16a-nav-cache.yaml
crow 17 offline-cache r_offline
crow 18 file-open r_open
crow 19 file-share-link r_share
flow 20 extra-keys 20-extra-keys.yaml v_extra_keys
crow 21 account-sheet-and-switch r_account
crow 23 terminal-theme r_theme
crow 24 details-addresses r_details

# Screenshots of every screen: light, dark, then the wallpaper's colours; each mode signs out and shows the signed-out screens
first=1
for mode in light dark wallpaper; do
  [ -n "$first" ] || sign_in_quiet
  first=
  extra=(-e "MODE=$mode")
  quiet "mode-$mode.yaml"
  flow "S-$mode" "screens-$mode" screens.yaml
  flow "S-$mode-search" "search-$mode" 14-search.yaml
  quiet sign-out.yaml
done
extra=()

sign_in_quiet
prep_file 11b
PRE=stop_edge flow 11a edge-stopped-terminal 11a-edge-stopped-terminal.yaml v_term 11a 3000 4567
PRE=stop_edge flow 11b edge-stopped-file-send 11b-edge-stopped-file-send.yaml v_send 11b

table
cat "$out/flows.md"
[ -z "${GITHUB_STEP_SUMMARY:-}" ] || cat "$out/flows.md" >>"$GITHUB_STEP_SUMMARY"
exit "$failed"
