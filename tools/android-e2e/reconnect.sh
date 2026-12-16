#!/usr/bin/env bash
# The reconnect matrix, sourced by run-flows.sh (it uses that script's machine, row, menv, out and flows).
# Each case changes the phone's network while three things are in flight, then checks all three:
#   terminal  an open terminal to e2e-a: the same shell (pid) answers a new command and the marker printed before is still on the screen
#   send      a RC_MB file from the phone to e2e-a (files.send): arrives complete, sha256 compared on the machine
#   receive   a RC_MB file from e2e-a to the phone (pb send --to <app>): arrives complete, sha256 compared on the phone
# The emulator's link is slowed (adb emu network speed) so the transfers are still running when the network changes; a case
# whose transfer had already finished is not exercised and fails with that reading.
rc_mb=${RC_MB:-100}; rc_bytes=$((rc_mb * 1048576))
rc_app_inbox=/data/user/0/cloud.paperboat.app/files/Inbox

net_state() { adb shell dumpsys connectivity 2>/dev/null | grep -E 'Active default network|NetworkAgentInfo\{' \
  | grep -oE 'Active default network: [0-9]+|type: [A-Z_]+\[[^]]*\]|state: [A-Z_]+/[A-Z_]+' | tr '\n' ' ' | cut -c1-300; }
net_wait() { local i; for i in $(seq 45); do adb shell ping -c1 -W2 10.0.2.2 >/dev/null 2>&1 && { echo "$((i * 2))s"; return 0; }; sleep 2; done; echo "no route to the host after 90s"; return 1; }
net_reset() { adb shell cmd connectivity airplane-mode disable; adb shell svc wifi enable; adb shell svc data enable
  adb emu network speed full >/dev/null 2>&1; net_wait >/dev/null; }
rc_ocr() { adb exec-out screencap -p >"$1"; command -v tesseract >/dev/null && tesseract "$1" - --psm 6 2>/dev/null; }

# The switches. pre_* put the phone in the state the case starts from.
pre_dw()  { adb shell svc wifi disable; net_wait; }
sw_wd()   { adb shell svc wifi disable; }
sw_dw()   { adb shell svc wifi enable; }
sw_ap()   { adb shell cmd connectivity airplane-mode enable; sleep 10; adb shell cmd connectivity airplane-mode disable; net_wait; }
sw_vpn()  { maestro test "${menv[@]}" -e "TAG=$rc_tag" --test-output-dir "$rc_dir/vpn" "$flows/rc-vpn-cycle.yaml" >"$rc_dir/vpn.log" 2>&1; v_vpn_on; }

rcflow() { # FILE [KEY=VAL...]: a helper flow of the current case
  local file=$1; shift; local args=() kv
  for kv in "$@"; do args+=(-e "$kv"); done
  maestro test "${menv[@]}" -e "TAG=$rc_tag" "${args[@]}" --test-output-dir "$rc_dir/${file%.yaml}" "$flows/$file" >"$rc_dir/${file%.yaml}.log" 2>&1
  local st=$?
  find "$rc_dir/${file%.yaml}" -path '*/screenshots/*.png' ! -name 'step-*' -exec cp {} "$out/shots/" \; 2>/dev/null
  return $st
}
m_big() { machine bash -c "find '$rc_m_inbox' -type f -printf '%s\n' 2>/dev/null | sort -n | tail -1"; }
d_big() { adb shell "ls -lA $rc_app_inbox 2>/dev/null" | tr -d '\r' | awk '{print $5}' | sort -n | tail -1; }
m_sha() { # the finished file of this case in the machine's inbox
  machine bash -c "f=\$(find '$rc_m_inbox' -type f -name 'rc-$rc_tag-send*' -size ${rc_bytes}c -print -quit); [ -n \"\$f\" ] && sha256sum \"\$f\" | cut -d' ' -f1"; }
d_sha() { local f; f=$(adb shell "find $rc_app_inbox -type f -name 'rc-$rc_tag-recv*' -size ${rc_bytes}c" | tr -d '\r' | head -1)
  [ -n "$f" ] && adb shell "sha256sum '$f'" | cut -d' ' -f1; }

rc_case() { # N TAG TITLE SWITCH [PRE]
  local n=$1 tag=$2 title=$3 sw=$4 pre=${5:-} mark after sha_send sha_recv up=6 s r t0
  rc_tag=$tag; rc_dir=$out/maestro/R$n-$tag; mkdir -p "$rc_dir"
  mark=RCMARK$(echo "$tag" | tr a-z A-Z); after=RCAFTER$(echo "$tag" | tr a-z A-Z)
  if [ -z "$ready" ]; then
    local why; why="$(cat "$stack/failed.txt" 2>/dev/null || echo 'the stack did not come up in time')"
    for k in terminal send receive; do row "R$n-$k" "$title: $k" FAIL "" "$why"; done; return
  fi
  rc_m_inbox=$(machine /usr/local/bin/pb inbox path | tr -d '\r')
  net_reset; [ -n "$pre" ] && $pre
  local started; started=$(net_state)
  echo "throttle: $(adb emu network speed 6000:6000 2>&1 | tr '\n' ' ' | cut -c1-100)"
  head -c "${rc_mb}M" /dev/urandom >"$out/logs/rc-$tag-send.bin"
  sha_send=$(sha256sum "$out/logs/rc-$tag-send.bin" | cut -d' ' -f1)
  adb push "$out/logs/rc-$tag-send.bin" "/sdcard/Download/rc-$tag-send.bin" >/dev/null
  adb shell am broadcast -a android.intent.action.MEDIA_SCANNER_SCAN_FILE -d "file:///sdcard/Download/rc-$tag-send.bin" >/dev/null
  rm -f "$out/logs/rc-$tag-send.bin"
  sha_recv=$(machine bash -c "head -c ${rc_mb}M /dev/urandom >/home/pbt/rc-$tag-recv.bin && sha256sum /home/pbt/rc-$tag-recv.bin" | cut -d' ' -f1)

  rcflow rc-send-start.yaml || echo "send start: maestro failed ($rc_dir/rc-send-start.log)"
  local id; id=$(app_id)
  : >"$rc_dir/pb-send.log"
  (timeout 900 docker exec -u pbt -e HOME=/home/pbt -e XDG_RUNTIME_DIR=/run/user/1000 "$ctr_a" /usr/local/bin/pb send "/home/pbt/rc-$tag-recv.bin" --to "$id" >"$rc_dir/pb-send.log" 2>&1 </dev/null &)
  rcflow rc-term-open.yaml "MARK=$mark" || echo "terminal open: maestro failed ($rc_dir/rc-term-open.log)"
  for _ in $(seq 40); do s=$(m_big); r=$(d_big); [ "${s:-0}" -ge $((up * 1048576)) ] && [ "${r:-0}" -ge $((up * 1048576)) ] && break; sleep 3; done
  s=${s:-0}; r=${r:-0}
  adb exec-out screencap -p >"$out/shots/R$n-$tag-before-switch.png"

  $sw; echo "switch $title: $(net_state)"
  local after_net; after_net=$(net_state)
  sleep 5; adb exec-out screencap -p >"$out/shots/R$n-$tag-files-5s.png"
  sleep 10; adb exec-out screencap -p >"$out/shots/R$n-$tag-files-15s.png"
  local note="at the switch send $((s / 1048576)) of $rc_mb MB, receive $((r / 1048576)) of $rc_mb MB; network before: $started; after: $after_net"
  local early=; { [ "$s" -ge "$rc_bytes" ] || [ "$r" -ge "$rc_bytes" ]; } && early=" (a transfer had finished before the switch: this case did not exercise it)"

  # terminal: reopen the open session and type a new command; up to three tries, each given 40 s to reach the machine
  local tev= tst=FAIL pid1= pid2= ocr=
  for t0 in 1 2 3; do
    rcflow rc-term-reopen.yaml "MARK=$after" || tev="$tev try $t0: maestro failed;"
    for _ in $(seq 20); do machine test -s "/tmp/rc-$tag-b.txt" && break; sleep 2; done
    machine test -s "/tmp/rc-$tag-b.txt" && break
  done
  pid1=$(machine cat "/tmp/rc-$tag-a.txt" 2>/dev/null | awk '{print $2}'); pid2=$(machine cat "/tmp/rc-$tag-b.txt" 2>/dev/null | awk '{print $2}')
  ocr=$(rc_ocr "$out/shots/R$n-$tag-terminal-screen.png"); echo "$ocr" >"$rc_dir/ocr.txt"
  local seen_before seen_after; seen_before=no; seen_after=no
  echo "$ocr" | grep -q "$mark" && seen_before=yes; echo "$ocr" | grep -q "$after" && seen_after=yes
  local ocr_ok=1; command -v tesseract >/dev/null || ocr_ok=
  if [ -n "$pid1" ] && [ "$pid1" = "$pid2" ] && { [ -z "$ocr_ok" ] || [ $seen_before = yes ]; }; then tst=PASS; fi
  row "R$n-terminal" "$title: terminal" $tst "R$n-$tag-terminal-screen.png" \
    "shell pid before ${pid1:-none} after ${pid2:-none} (same shell = same session; try $t0); marker before the switch on screen (OCR): $seen_before, new output: $seen_after; $tev$note"

  # send / receive: the file complete, the sha256 equal on the receiving side
  local ssha rsha
  for _ in $(seq 100); do ssha=$(m_sha); rsha=$(d_sha); [ -n "$ssha" ] && [ -n "$rsha" ] && break; sleep 3; done
  rcflow rc-files.yaml || true
  local sst=FAIL rst=FAIL
  [ -n "$ssha" ] && [ "$ssha" = "$sha_send" ] && [ -z "$early" ] && sst=PASS
  [ -n "$rsha" ] && [ "$rsha" = "$sha_recv" ] && [ -z "$early" ] && rst=PASS
  row "R$n-send" "$title: send phone to machine" $sst "R$n-$tag-files-15s.png" \
    "machine sha256 ${ssha:+${ssha:0:12}} want ${sha_send:0:12}; status screens R$n-$tag-files-5s/15s and rc-$tag-files-after$early; $note"
  row "R$n-receive" "$title: receive machine to phone" $rst "R$n-$tag-files-15s.png" \
    "phone sha256 ${rsha:+${rsha:0:12}} want ${sha_recv:0:12}; pb send: $(tr '\n' ' ' <"$rc_dir/pb-send.log" | cut -c1-120)$early; $note"

  adb shell "find $rc_app_inbox -type f -size +1M -delete" 2>/dev/null
  machine bash -c "find '$rc_m_inbox' /home/pbt -maxdepth 1 -type f -name 'rc-*' -delete"
  adb shell "rm -f /sdcard/Download/rc-$tag-send.bin"
  net_reset
}

reconnect_matrix() {
  quiet _vpn-on.yaml
  rc_case 1 wifidata  "Wi-Fi to mobile data"       sw_wd
  rc_case 2 datawifi  "mobile data to Wi-Fi"       sw_dw pre_dw
  rc_case 3 airplane   "airplane mode 10 s"         sw_ap
  rc_case 4 vpncycle  "VPN off, then on"           sw_vpn
  adb emu network speed full >/dev/null 2>&1
}
