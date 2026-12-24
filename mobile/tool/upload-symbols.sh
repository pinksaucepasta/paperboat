#!/usr/bin/env bash
# Uploads the Dart debug symbols and the R8 map of an APK to GlitchTip project "mobile", so its stack traces read as source.
# The folder is what .github/actions/android-apk keeps as the artifact paperboat-android-symbols. A tracker that does not
# answer only warns: the folder can be uploaded later with the same command. sentry-cli is the release binary, pinned and
# checked like tools/console-sourcemaps.sh.
# usage: SENTRY_AUTH_TOKEN=... DSN=... upload-symbols.sh FOLDER
set -euo pipefail
cd "$1"
version=3.8.2 arch=$(uname -m)
case $arch in
  x86_64) sha256=c958865f9d4000183509ea21b1f04925d5390de6d8d87386b9e69f2b305070c3 ;;
  aarch64) sha256=b6e49fca868a36d20da2ada1832a0ce2f9ac7012c128207518b09d6b6c991f4d ;;
  *) echo "no pinned sentry-cli for $arch" >&2; exit 1 ;;
esac
export SENTRY_ORG=paperboat SENTRY_PROJECT=mobile
SENTRY_URL=$(printf %s "$DSN" | sed -n 's#^https://[^@/]*@\([^/]*\)/.*#https://\1#p')
export SENTRY_URL
[ -n "$SENTRY_URL" ] && [ -n "$SENTRY_AUTH_TOKEN" ] || { echo "SENTRY_DSN_MOBILE or GLITCHTIP_MOBILE_UPLOAD_TOKEN is not set" >&2; exit 1; }
[ -d symbols ] && [ -s mapping.txt ] && [ -s proguard-uuid ] || { echo "$1 lacks symbols, mapping.txt or proguard-uuid" >&2; exit 1; }
if ! curl -sS -o /dev/null --connect-timeout 10 --max-time 20 --retry 2 --retry-connrefused "$SENTRY_URL/"; then
  echo "::warning::The error tracker at $SENTRY_URL does not answer. The symbols were not uploaded; they are in the artifact paperboat-android-symbols, for mobile/tool/upload-symbols.sh later."
  exit 0
fi
cli=$(mktemp)
trap 'rm -f "$cli"' EXIT
curl -fsSL --max-time 180 -o "$cli" "https://github.com/getsentry/sentry-cli/releases/download/$version/sentry-cli-Linux-$arch"
echo "$sha256  $cli" | sha256sum -c -
chmod 755 "$cli"
status=0
"$cli" debug-files upload symbols || status=1
"$cli" upload-proguard --uuid "$(cat proguard-uuid)" mapping.txt || status=1
exit "$status"
