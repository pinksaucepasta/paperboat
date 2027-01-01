#!/bin/sh
set -eu

usage() {
  echo "usage: $0 --platform PLATFORM --architecture ARCH --output FILE --version VERSION --server-url URL --release-url URL" >&2
  exit 64
}

platform=
architecture=
output=
version=
server_url=
release_url=

while [ "$#" -gt 0 ]; do
  case "$1" in
    --platform|--architecture|--output|--version|--server-url|--release-url)
      [ "$#" -ge 2 ] || usage
      case "$1" in
        --platform) platform=$2 ;;
        --architecture) architecture=$2 ;;
        --output) output=$2 ;;
        --version) version=$2 ;;
        --server-url) server_url=$2 ;;
        --release-url) release_url=$2 ;;
      esac
      shift 2
      ;;
    *) usage ;;
  esac
done

case "$platform/$architecture" in
  linux/amd64|linux/arm64|darwin/arm64|windows/amd64|windows/arm64) ;;
  *) echo "unsupported release target: $platform/$architecture" >&2; exit 1 ;;
esac

[ -n "$output" ] || usage
[ -n "$version" ] || usage
case "$version" in
  20[0-9][0-9].[0-9][0-9].[0-9][0-9].* ) ;;
  *) echo "invalid release version: $version" >&2; exit 1 ;;
esac
case "$server_url" in
  https://*) ;;
  *) echo "release server URL must use HTTPS" >&2; exit 1 ;;
esac
case "$release_url" in
  https://*) ;;
  *) echo "release metadata URL must use HTTPS" >&2; exit 1 ;;
esac
# Keep the control plane and update origin as one endpoint. The legacy flag is
# accepted so older workflow invocations remain parse-compatible.
release_url="$server_url"

# Release-only configuration: never place a Paperboat DSN in source defaults.
# Restrict characters before composing Go linker flags (a DSN is a public key).
case "${SENTRY_DSN:-}" in
  *[!A-Za-z0-9:/@.-]*) echo "invalid characters in SENTRY_DSN" >&2; exit 1 ;;
esac
printf '%s\n' "${SENTRY_DSN:-}" | LC_ALL=C grep -Eq '^https://[A-Za-z0-9]+@[A-Za-z0-9.-]+(:[0-9]+)?/[0-9]+$' || {
  echo "official release requires a valid HTTPS SENTRY_DSN" >&2
  exit 1
}

output_dir=$(dirname -- "$output")
mkdir -p "$output_dir"
if [ -e "$output" ] || [ -L "$output" ]; then
  echo "refusing to overwrite release asset: $output" >&2
  exit 1
fi

ldflags="-s -w -X github.com/pinksaucepasta/paperboat/cli/internal/buildinfo.DefaultSentryDSN=$SENTRY_DSN -X github.com/pinksaucepasta/paperboat/cli/internal/buildinfo.DefaultSentryRelease=paperboat:$version -X github.com/pinksaucepasta/paperboat/cli/internal/buildinfo.Distribution=official -X github.com/pinksaucepasta/paperboat/cli/internal/buildinfo.Version=$version -X github.com/pinksaucepasta/paperboat/cli/internal/buildinfo.Commit=${GITHUB_SHA:-unknown} -X github.com/pinksaucepasta/paperboat/cli/internal/buildinfo.ProtocolVersion=1 -X github.com/pinksaucepasta/paperboat/cli/internal/buildinfo.DefaultServerURL=$server_url -X github.com/pinksaucepasta/paperboat/cli/internal/buildinfo.DefaultReleaseURL=$release_url"
# Windows dialogs read the program name from the version resource: write it with this release's version.
tray_ldflags="-s -w"
if [ "$platform" = windows ]; then
  go run ./tools/mkwinres -arch "$architecture" -out "cmd/pb/windows_manifest_windows_${architecture}.syso" -version "$version"
  go run ./tools/mkwinres -tray -arch "$architecture" -out "cmd/pb-tray/winres_windows_${architecture}.syso" -version "$version"
  tray_ldflags="$tray_ldflags -H=windowsgui" # a GUI program: no console window at sign-in
fi
# The menu bar app rides inside pb (internal/traybin, -tags traybundle), so the one signed pb asset and its update
# carry it: built first, for the same platform.
CGO_ENABLED=0 GOOS="$platform" GOARCH="$architecture" go build \
  -buildvcs=false \
  -trimpath \
  -ldflags "$tray_ldflags" \
  -o internal/traybin/pb-tray \
  ./cmd/pb-tray
# The licence texts of what is linked in (`pb version --licenses`), for this platform.
go run github.com/pinksaucepasta/paperboat/shared/notices/gen -goos "$platform" -goarch "$architecture" -extra 'upstream/licenses/*' \
  -o ../shared/notices/notices.txt.gz ./cmd/pb ./cmd/pb-tray
CGO_ENABLED=0 GOOS="$platform" GOARCH="$architecture" go build \
  -buildvcs=false \
  -trimpath \
  -tags traybundle,notices \
  -ldflags "$ldflags" \
  -o "$output" \
  ./cmd/pb

[ -f "$output" ] && [ ! -L "$output" ] || { echo "release build did not produce a regular file: $output" >&2; exit 1; }
chmod 0755 "$output"
