#!/usr/bin/env bash
# The smoke job (.github/workflows/mobile.yml, job smoke): the APK installs, starts and stays up on a booted emulator.
# A crash at start (a missing native library, the Go core failing to load, an exception before the first frame) fails it;
# the screenshot shows the first screen. Sign-in needs a server: the e2e job covers that.
#
# adb is a transport that drops a call now and then (run 49631438192 exited 255 on one, with the app fine): every call
# that only collects evidence is retried and never ends the script. Only the app decides pass or fail.
# Environment: APK (default apk/app-release.apk), OUT (default smoke-out).
set -uo pipefail
cd "$(dirname "$0")/../.." || exit 2
apk=${APK:-apk/app-release.apk}
out=${OUT:-smoke-out}
mkdir -p "$out"

try() { # NAME COMMAND...: up to 4 tries, a failure is reported and returned, never fatal
  local name=$1 n; shift
  echo "adb: $name"
  for n in 1 2 3 4; do "$@" && return 0; echo "adb: $name failed (try $n)"; sleep 3; done
  return 1
}

try install adb install -r "$apk" || { echo "the APK did not install"; exit 1; }
try "clear logcat" adb logcat -c
try "start the app" adb shell am start -W -n cloud.paperboat.app/.MainActivity
sleep 30
try "screenshot" sh -c "adb exec-out screencap -p >'$out/first-screen.png' && [ -s '$out/first-screen.png' ]"
try "read logcat" sh -c "adb logcat -d >'$out/logcat.txt'"
pid=$(adb shell pidof cloud.paperboat.app 2>/dev/null | tr -d '\r')
if [ -z "$pid" ] || grep -E 'FATAL EXCEPTION|UnsatisfiedLinkError|Fatal signal' "$out/logcat.txt"; then
  echo "the app is not running 30 s after start"
  grep -E -A20 'FATAL EXCEPTION|UnsatisfiedLinkError|Fatal signal' "$out/logcat.txt" | head -80
  exit 1
fi
echo "the app is running (pid $pid)"
