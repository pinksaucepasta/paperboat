#!/usr/bin/env bash
# Signs a built APK with the release key and proves the result: our certificate and no other, and the release's version.
# usage: sign-apk.sh IN.apk OUT.apk YYYY.MM.DD.X
# PAPERBOAT_ANDROID_KEYSTORE (the PKCS#12 keystore, base64) and PAPERBOAT_ANDROID_KEYSTORE_PASSWORD come from the release
# environment's secrets. Without them this fails: a release is never published with the debug key.
set -euo pipefail
[ "$#" -eq 3 ] || { echo "usage: sign-apk.sh IN.apk OUT.apk YYYY.MM.DD.X" >&2; exit 2; }
in=$1 out=$2 version=$3
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
for name in PAPERBOAT_ANDROID_KEYSTORE PAPERBOAT_ANDROID_KEYSTORE_PASSWORD; do
  [ -n "${!name:-}" ] || { echo "sign-apk: $name is not set; a release APK must be signed with the release key" >&2; exit 1; }
done
code=$("$here/version-code.sh" "$version")
tools=$(find "$ANDROID_HOME/build-tools" -mindepth 1 -maxdepth 1 -type d | sort -V | tail -n 1)

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
(umask 077 && printf %s "$PAPERBOAT_ANDROID_KEYSTORE" | base64 -d > "$work/release.p12")
"$tools/apksigner" sign --ks "$work/release.p12" --ks-type PKCS12 --ks-key-alias paperboat \
  --ks-pass env:PAPERBOAT_ANDROID_KEYSTORE_PASSWORD --v4-signing-enabled false --out "$out" "$in"
rm -f "$work/release.p12"

"$tools/apksigner" verify --print-certs "$out" > "$work/certs"
found=$(sed -n 's/.*certificate SHA-256 digest: \([0-9a-f]*\)$/\1/p' "$work/certs" | sort -u)
expected=$(cat "$here/../android/release-cert.sha256")
[ "$found" = "$expected" ] || { echo "sign-apk: the APK is signed by '$found', expected our certificate $expected" >&2; exit 1; }
"$tools/zipalign" -c -P 16 4 "$out" || { echo "sign-apk: the APK's libraries are not aligned to 16 KB pages" >&2; exit 1; }
"$tools/aapt2" dump badging "$out" > "$work/badging"
grep -q "^package: name='cloud.paperboat.app' versionCode='$code' versionName='$version'" "$work/badging" ||
  { echo "sign-apk: the APK is not version $version (code $code): $(head -n 1 "$work/badging")" >&2; exit 1; }
! grep -q '^application-debuggable' "$work/badging" || { echo "sign-apk: the APK is debuggable" >&2; exit 1; }
echo "signed $(basename "$out"): version $version, code $code, certificate $found"
