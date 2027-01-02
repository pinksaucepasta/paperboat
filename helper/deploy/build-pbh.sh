#!/bin/sh
# Build pbh as it is released. package-selfhost.sh packs it; the CI job `package` builds and starts it on a machine of each architecture.
#   helper/deploy/build-pbh.sh VERSION amd64|arm64 OUTPUT_FILE
# The addresses come from PAPERBOAT_SELFHOST_ADDRESS_URL, _DOCS_URL and _RELEASE_URL, where it reports its own errors from SENTRY_DSN (empty: nowhere).
set -eu
[ "$#" -eq 3 ] || { echo 'Usage: build-pbh.sh VERSION amd64|arm64 OUTPUT_FILE' >&2; exit 2; }
version=$1 arch=$2 output=$3 module=github.com/pinksaucepasta/paperboat
cd "$(dirname -- "$0")/.."
go run $module/shared/notices/gen -goos linux -goarch "$arch" -o ../shared/notices/notices.txt.gz ./cmd/pbh
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath -tags notices -ldflags "-s -w -X $module/shared/buildinfo.Version=$version -X $module/shared/buildinfo.Commit=$(git rev-parse --verify HEAD) -X main.defaultAddressURL=${PAPERBOAT_SELFHOST_ADDRESS_URL:?} -X main.defaultReleaseURL=${PAPERBOAT_SELFHOST_RELEASE_URL:?} -X main.defaultDocsURL=${PAPERBOAT_SELFHOST_DOCS_URL:?} -X $module/shared/reporting.DefaultDSN=${SENTRY_DSN:-} -X $module/shared/reporting.DefaultRelease=paperboat-selfhost:$version" -o "$output" ./cmd/pbh
