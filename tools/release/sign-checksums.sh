#!/usr/bin/env bash
# Writes the signed SHA256SUMS and the installers into $RUNNER_TEMP/release-sums.
# usage (a release workflow step, from cli/): bash ../tools/release/sign-checksums.sh
# env: RUNNER_TEMP RELEASE_VERSION PAPERBOAT_RELEASE_SIGNING_KEY
set -euo pipefail
test -n "$PAPERBOAT_RELEASE_SIGNING_KEY"
sums="$RUNNER_TEMP/release-sums"
mkdir "$sums"
cp "$RUNNER_TEMP/candidate-artifacts/"* "$RUNNER_TEMP/candidate-android/app-release.apk" "$sums/"
key="$RUNNER_TEMP/release-signing-key"
trap 'rm -f "$key"' EXIT
(umask 077 && printf '%s\n' "$PAPERBOAT_RELEASE_SIGNING_KEY" > "$key")
# The installers carry the public key; this refuses a release neither of them can verify.
sh tools/sign-release-assets.sh "$sums" "$RELEASE_VERSION" "$key" tools/install.sh tools/install.ps1
rm -f "$key"
# The new assets are the Android APK, the checksum file, its signature and the three installers (get.<domain> and
# get.<domain>/selfhost serve them from the Latest release, so a one-liner runs the script of the release it
# installs); the five products upload from candidate-artifacts.
find "$sums" -type f ! -name SHA256SUMS ! -name SHA256SUMS.sig ! -name app-release.apk -delete
cp tools/install.sh tools/install.ps1 "$sums/"
cp ../helper/deploy/install.sh "$sums/selfhost-install.sh"
test "$(grep -c . "$sums/SHA256SUMS")" = 7
