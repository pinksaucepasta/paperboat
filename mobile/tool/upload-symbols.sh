#!/usr/bin/env bash
# Uploads the Dart debug symbols and the R8 map of the APK just built to GlitchTip project "mobile", so its stack traces
# read as source. sentry-cli is the release binary, pinned and checked like tools/console-sourcemaps.sh.
# usage: SENTRY_AUTH_TOKEN=... DSN=... upload-symbols.sh PROGUARD_UUID
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."
version=3.8.2 sha256=c958865f9d4000183509ea21b1f04925d5390de6d8d87386b9e69f2b305070c3
export SENTRY_ORG=paperboat SENTRY_PROJECT=mobile
SENTRY_URL=$(printf %s "$DSN" | sed -n 's#^https://[^@/]*@\([^/]*\)/.*#https://\1#p')
export SENTRY_URL
[ -n "$SENTRY_URL" ] && [ -n "$SENTRY_AUTH_TOKEN" ] || { echo "SENTRY_DSN_MOBILE or GLITCHTIP_MOBILE_UPLOAD_TOKEN is not set" >&2; exit 1; }
trap 'rm -f sentry-cli' EXIT
curl -fsSL --max-time 180 -o sentry-cli "https://github.com/getsentry/sentry-cli/releases/download/$version/sentry-cli-Linux-x86_64"
echo "$sha256  sentry-cli" | sha256sum -c -
chmod 755 sentry-cli
status=0
./sentry-cli debug-files upload build/symbols || status=1
./sentry-cli upload-proguard --uuid "$1" build/app/outputs/mapping/release/mapping.txt || status=1
exit "$status"
