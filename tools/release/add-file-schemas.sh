#!/usr/bin/env bash
# Writes the release's file schemas, as its own pb prints them, beside the checksums.
# usage (a release workflow step, from cli/): bash ../tools/release/add-file-schemas.sh
# env: RUNNER_TEMP RELEASE_VERSION
set -euo pipefail
# The bytes of `pb <file> schema` for this release ($id names it), so a "$schema" key can point at
# https://github.com/<owner>/<repo>/releases/latest/download/<name>.schema.json or at the tag's copy.
# This runner's own architecture runs the binary; both print the same bytes.
case "$(uname -m)" in aarch64 | arm64) arch=arm64 ;; *) arch=amd64 ;; esac
pb="$RUNNER_TEMP/candidate-artifacts/pb-linux-$arch"
chmod +x "$pb"
export HOME="$RUNNER_TEMP/schema-home"
mkdir -p "$HOME"
"$pb" policy schema > "$RUNNER_TEMP/release-sums/policy.schema.json"
"$pb" recipe schema > "$RUNNER_TEMP/release-sums/recipe.schema.json"
"$pb" config sync schema > "$RUNNER_TEMP/release-sums/config-sync.schema.json"
for name in policy recipe config-sync; do
  grep -qF "\"\$id\": \"urn:paperboat:schema:$name:$RELEASE_VERSION\"" "$RUNNER_TEMP/release-sums/$name.schema.json"
done
