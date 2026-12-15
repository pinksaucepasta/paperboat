#!/usr/bin/env bash
# Android end to end (.github/workflows/mobile.yml, job e2e): the release APK on an emulator against a real Paperboat
# stack on this machine, so a user never meets a bug a CI run could have shown.
#
# The stack is server/internal/app TestE2EAndroidStack: TestE2ECore's server, managed edge (Pebble certificates) and two
# paired machines in systemd containers (e2e-a, e2e-b), kept running. The emulator boots in parallel, gets the stack's CAs
# and names in /system (the Go core reads /system/etc/security/cacerts and /etc/hosts), then tools/android-e2e/drive.py runs
# every flow and writes flows.md. Nothing here stops at a first failure: every flow runs and the exit status is the sum.
#
# Needs: docker, go (.go-version), the Android SDK (platform-tools, emulator, system-images;android-35;google_apis;x86_64),
# KVM, sudo, openssl, tesseract and ImageMagick. Environment: APK (default apk/app-release.apk), OUT (default android-e2e-out).
set -uo pipefail
cd "$(dirname "$0")/../.." || exit 2
root=$PWD
out=${OUT:-$root/android-e2e-out}
apk=${APK:-$root/apk/app-release.apk}
stack=$out/stack
host=e2e-server.example.test
mkdir -p "$out/shots" "$out/logs" "$stack"
step() { printf '\n== %s (%s)\n' "$*" "$(date +%T)"; }

# --- host: the edge listens on 80 and 443, the server's name resolves, PostgreSQL for the server
step "host"
echo "127.0.0.1 $host" | sudo tee -a /etc/hosts >/dev/null
sudo sysctl -w net.ipv4.ip_unprivileged_port_start=80 >/dev/null
docker rm -f android-e2e-pg >/dev/null 2>&1
docker run -d --name android-e2e-pg -p 5432:5432 -e POSTGRES_PASSWORD=postgres -e POSTGRES_DB=e2e_test postgres:17 >/dev/null
for _ in $(seq 60); do docker exec android-e2e-pg pg_isready -U postgres -d e2e_test -q 2>/dev/null && break; sleep 1; done
export PAPERBOAT_TEST_DATABASE_DSN='postgres://postgres:postgres@localhost:5432/e2e_test?sslmode=disable'

# --- the stack, in the background: building pb, the edge and the relay takes minutes
step "stack (background)"
(
  cd server && go test -c -o "$out/stack.test" ./internal/app || { echo "the stack test did not compile" >"$stack/failed.txt"; exit 1; }
  cd internal/app && exec env PAPERBOAT_E2E_ANDROID_DIR="$stack" "$out/stack.test" -test.run '^TestE2EAndroidStack$' -test.v -test.timeout 55m
) >"$out/logs/stack.log" 2>&1 &
stack_pid=$!

# --- the emulator, in the background: /system writable so the CA and the name can go in it
boot_wait() { timeout 400 sh -c 'until [ "$(adb shell getprop sys.boot_completed 2>/dev/null | tr -d "\r")" = 1 ]; do sleep 3; done'; }
emulator_up() {
  echo no | avdmanager create avd -n e2e -k 'system-images;android-35;google_apis;x86_64' -d pixel_6 --force
  nohup "$ANDROID_HOME/emulator/emulator" -avd e2e -no-window -no-audio -no-boot-anim -no-snapshot -gpu swiftshader_indirect \
    -writable-system -memory 3072 -cores 2 -partition-size 4096 >"$out/logs/emulator.log" 2>&1 &
  adb wait-for-device && boot_wait || return 1
  adb root && adb wait-for-device
  adb disable-verity
  adb reboot; sleep 15; adb wait-for-device && boot_wait || return 1
  adb root && adb wait-for-device
  adb remount
}
step "emulator (background)"
emulator_up >"$out/logs/emulator-setup.log" 2>&1 &
emulator_pid=$!
wait "$emulator_pid"; emulator_ok=$?
echo "emulator setup exit $emulator_ok"; tail -5 "$out/logs/emulator-setup.log"

# --- Chrome 142 and later asks before a page reaches a private address (Local Network Access, "Connect to nearby devices?").
# The image's Chrome is older: replace it with a recent Chromium snapshot (org.chromium.chrome), and say which one ran.
chrome_update() {
  local version major base rev
  version=$(adb shell dumpsys package com.android.chrome | sed -n 's/.*versionName=//p' | head -1 | tr -d '\r')
  major=${version%%.*}
  echo "image Chrome: ${version:-none}"
  if [ "${major:-0}" -ge 142 ] 2>/dev/null; then return 0; fi
  base=https://storage.googleapis.com/chromium-browser-snapshots/Android
  rev=$(curl -fsS --max-time 30 "$base/LAST_CHANGE") || { echo "no Chromium snapshot revision"; return 1; }
  curl -fsS --max-time 900 -o "$out/chrome-android.zip" "$base/$rev/chrome-android.zip" || return 1
  unzip -o -j -q "$out/chrome-android.zip" '*ChromePublic.apk' -d "$out/chromium" || return 1
  adb install -r "$out/chromium/ChromePublic.apk" || return 1
  echo "replaced with Chromium snapshot r$rev: $(adb shell dumpsys package org.chromium.chrome | sed -n 's/.*versionName=//p' | head -1)"
}
step "browser version"
if [ "$emulator_ok" = 0 ]; then chrome_update 2>&1 | tee "$out/logs/chrome-update.log" | tail -6; fi
rm -rf "$out/chrome-android.zip" "$out/chromium"

# --- wait for the stack (a failed step writes failed.txt)
step "wait for the stack"
for _ in $(seq 2700); do
  [ -s "$stack/ready.json" ] || [ -s "$stack/failed.txt" ] || ! kill -0 "$stack_pid" 2>/dev/null && break
  sleep 1
done
if [ -s "$stack/ready.json" ]; then echo "stack ready"; else echo "the stack did not come up"; tail -40 "$out/logs/stack.log"; fi

# --- the phone side: CAs and names in /system, the browser's flags, the APK
setup_phone() {
  [ -s "$stack/ready.json" ] || return 1
  python3 - "$stack/server-roots.pem" "$out/certs" <<'PY'
import os, re, sys
os.makedirs(sys.argv[2], exist_ok=True)
for i, cert in enumerate(re.findall(r"-----BEGIN CERTIFICATE-----.*?-----END CERTIFICATE-----", open(sys.argv[1]).read(), re.S)):
    open(f"{sys.argv[2]}/c{i}.pem", "w").write(cert + "\n")
PY
  if adb shell touch /system/etc/.rw 2>/dev/null; then
    adb shell rm /system/etc/.rw
    writable=1
  else
    # no writable /system: bind mounts over the CA directory and hosts file (apps forked later see them)
    echo "/system is read-only: using bind mounts"
    adb shell "mkdir -p /data/local/tmp/cacerts && cp /system/etc/security/cacerts/* /data/local/tmp/cacerts/ && cp /system/etc/hosts /data/local/tmp/hosts"
    writable=0
  fi
  cacerts=/system/etc/security/cacerts; hosts=/system/etc/hosts
  [ "$writable" = 1 ] || { cacerts=/data/local/tmp/cacerts; hosts=/data/local/tmp/hosts; }
  for f in "$out"/certs/*.pem; do
    adb push "$f" "$cacerts/$(openssl x509 -subject_hash_old -noout -in "$f").0" >/dev/null
  done
  adb shell "chmod 644 $cacerts/*; restorecon -R $cacerts"
  adb shell "echo '10.0.2.2 $host' >> $hosts"
  if [ "$writable" = 0 ]; then adb shell "mount -o bind $cacerts /system/etc/security/cacerts && mount -o bind $hosts /system/etc/hosts"; fi
  adb shell grep -q "$host" /system/etc/hosts || { echo "the server's name is not in /system/etc/hosts"; return 1; }
  # Chrome: no first-run screens, no HTTPS upgrade of the app's http:// names (honoured on a debuggable build)
  adb shell "echo '_ --disable-fre --no-first-run --no-default-browser-check --disable-features=HttpsUpgrades' >/data/local/tmp/chrome-command-line; chmod 755 /data/local/tmp/chrome-command-line"
  for s in window_animation_scale transition_animation_scale animator_duration_scale; do adb shell settings put global $s 0; done
  adb shell input keyevent 82
}
step "phone"
phone_ok=1
if [ "$emulator_ok" = 0 ] && setup_phone >"$out/logs/phone-setup.log" 2>&1; then phone_ok=0; fi
cat "$out/logs/phone-setup.log" 2>/dev/null | tail -8
if [ "$phone_ok" = 0 ]; then
  adb logcat -c
  adb logcat -v threadtime >"$out/logs/logcat.txt" 2>&1 &
  adb install -r "$apk" || phone_ok=1
fi

# --- the flows
status=0
step "flows"
if [ "$phone_ok" = 0 ]; then
  OUT=$out READY=$stack/ready.json python3 -I "$root/tools/android-e2e/drive.py" || status=1
else
  echo "the emulator or the APK did not come up: every flow fails"
  : >"$out/logs/logcat.txt"
  [ -s "$stack/failed.txt" ] || printf 'the emulator or the APK did not come up (see emulator-setup.log and phone-setup.log)\n' >"$stack/failed.txt"
  OUT=$out READY=/nonexistent python3 -I "$root/tools/android-e2e/drive.py"; status=1
fi
cat "$out/flows.md" 2>/dev/null

# --- logs and teardown, whatever happened
step "collect logs"
adb logcat -d -v threadtime >"$out/logs/logcat-full.txt" 2>&1
grep -E 'GoLog|flutter|AndroidRuntime|paperboat' "$out/logs/logcat-full.txt" >"$out/logs/logcat-app.txt"
touch "$stack/android-stop"
for c in $(docker ps -a --format '{{.Names}}' | grep '^e2e-[ab]-'); do
  docker exec "$c" journalctl --no-pager -u 'paperboat*' >"$out/logs/${c%-*}.daemon.log" 2>&1 || true
done
for _ in $(seq 60); do kill -0 "$stack_pid" 2>/dev/null || break; sleep 1; done
for f in server.log edge.log failed.txt; do cp "$stack/$f" "$out/logs/" 2>/dev/null; done
adb emu kill >/dev/null 2>&1
docker ps -aq --filter name='^e2e-' | xargs -r docker rm -f; docker rm -f android-e2e-pg >/dev/null 2>&1
rm -f "$out/stack.test"
[ -z "${GITHUB_STEP_SUMMARY:-}" ] || cat "$out/flows.md" >>"$GITHUB_STEP_SUMMARY" 2>/dev/null
exit $status
