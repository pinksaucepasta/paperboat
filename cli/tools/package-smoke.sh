#!/bin/sh
# Build the official release package of one Linux or macOS target and smoke-test it. The release workflow runs it at a tag and test.yml on
# every commit (with placeholder endpoints and a DSN of the right shape), so a package that cannot be built or started fails the commit, not the release.
#   cli/tools/package-smoke.sh PLATFORM ARCH OUTPUT VERSION SERVER_URL RELEASE_URL     (SENTRY_DSN and GITHUB_SHA in the environment; OUTPUT is relative to cli/)
set -eu
[ "$#" -eq 6 ] || { echo "usage: $0 PLATFORM ARCH OUTPUT VERSION SERVER_URL RELEASE_URL" >&2; exit 64; }
platform=$1 architecture=$2 output=$3 version=$4
cd "$(dirname "$0")/.."
./tools/build-release-asset.sh --platform "$platform" --architecture "$architecture" --output "$output" --version "$version" \
  --server-url "$5" --release-url "$6"
if [ "$platform" = darwin ]; then # arm64 macOS kills an unsigned executable: sign it ad hoc, as the release does
  codesign --force --sign - "$output"
  codesign --verify --strict "$output"
else
  file "$output" | grep -E 'ELF|executable'
fi
if ! version_output=$("$output" --version); then
  echo "$platform candidate failed its version smoke test: $output" >&2
  exit 1
fi
version_line=$(printf '%s\n' "$version_output" | grep -Eo 'Version[[:space:]]+[0-9A-Za-z._-]+' | tail -n 1 || true)
if [ "$version_line" != "Version $version" ]; then
  echo "$platform candidate reported an unexpected version: ${version_line:-<missing>} (want $version)" >&2
  exit 1
fi
