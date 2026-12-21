#!/usr/bin/env bash
# Prepares the booted emulator (reactivecircus/android-emulator-runner started it with -writable-system) for the flows:
# the stack's CAs and the server's name go in /system (the Go core reads /system/etc/security/cacerts and /etc/hosts),
# the APK is installed, and the screen stays on with a PIN set (Android asks for one before it installs a CA).
# Needs $OUT/stack/ready.json (stack.sh) and APK.
set -uo pipefail
out=${OUT:?}; apk=${APK:?}; stack=$out/stack; host=e2e-server.example.test

boot_wait() { timeout 400 sh -c 'until [ "$(adb shell getprop sys.boot_completed 2>/dev/null | tr -d "\r")" = 1 ]; do sleep 3; done'; }

# /system writable: root, no verity, one reboot, remount
adb root && adb wait-for-device
adb disable-verity
adb reboot; sleep 15; adb wait-for-device && boot_wait || { echo "the emulator did not come back from its reboot"; exit 1; }
adb root && adb wait-for-device
adb remount

python3 - "$stack/server-roots.pem" "$out/certs" <<'PY'
import os, re, sys
os.makedirs(sys.argv[2], exist_ok=True)
for i, cert in enumerate(re.findall(r"-----BEGIN CERTIFICATE-----.*?-----END CERTIFICATE-----", open(sys.argv[1]).read(), re.S)):
    open(f"{sys.argv[2]}/c{i}.pem", "w").write(cert + "\n")
PY
cacerts=/system/etc/security/cacerts; hosts=/system/etc/hosts
if adb shell touch /system/etc/.rw 2>/dev/null; then
  adb shell rm /system/etc/.rw
else
  # no writable /system: bind mounts over the CA directory and the hosts file (apps started later see them)
  echo "/system is read-only: using bind mounts"
  adb shell "mkdir -p /data/local/tmp/cacerts && cp /system/etc/security/cacerts/* /data/local/tmp/cacerts/ && cp /system/etc/hosts /data/local/tmp/hosts"
  cacerts=/data/local/tmp/cacerts; hosts=/data/local/tmp/hosts
fi
for f in "$out"/certs/*.pem; do
  adb push "$f" "$cacerts/$(openssl x509 -subject_hash_old -noout -in "$f").0" >/dev/null
done
adb shell "chmod 644 $cacerts/*; restorecon -R $cacerts"
adb shell "echo '10.0.2.2 $host' >> $hosts"
if [ "$cacerts" != /system/etc/security/cacerts ]; then adb shell "mount -o bind $cacerts /system/etc/security/cacerts && mount -o bind $hosts /system/etc/hosts"; fi
adb shell grep -q "$host" /system/etc/hosts || { echo "the server's name is not in /system/etc/hosts"; exit 1; }

# Chrome: no first-run screens (honoured on a debuggable build)
adb shell "echo '_ --disable-fre --no-first-run --no-default-browser-check' >/data/local/tmp/chrome-command-line; chmod 755 /data/local/tmp/chrome-command-line"
# No screen lock here: a locked screen hides every app from Maestro. Flow 05 sets the PIN Android asks for before a CA
# install and clears it again (run-flows.sh).
adb shell svc power stayon true
adb shell locksettings clear --old 1234 >/dev/null 2>&1
adb shell wm dismiss-keyguard
adb shell input keyevent 82
adb shell cmd statusbar add-tile cloud.paperboat.app/cloud.paperboat.app.vpn.PaperboatTileService >/dev/null 2>&1 # when the build has the tile
adb install -r "$apk" || { echo "the APK did not install"; exit 1; }
adb shell pm grant com.android.chrome android.permission.POST_NOTIFICATIONS # no "Chrome notifications make things easier" sheet over the pages
adb shell dumpsys package com.android.chrome | sed -n 's/.*versionName=/Chrome /p' | head -1
