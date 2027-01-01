#!/usr/bin/env bash
# Builds the Go core (cli/mobile) into android/app/libs/core.aar (gitignored) with gomobile, stamped like pb's
# device builds (AGENTS.md): Version=$PAPERBOAT_RELEASE or dev-<sha>, Commit, ProtocolVersion=1. gomobile is pinned.
set -euo pipefail

REPO_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
GOMOBILE_VERSION="v0.0.0-20261210021432-8278c22f72ca"
OUT="${REPO_DIR}/mobile/android/app/libs/core.aar"

COMMIT="$(git -C "${REPO_DIR}" rev-parse HEAD)"
BUILDINFO="github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
STAMP="-X ${BUILDINFO}.Version=${PAPERBOAT_RELEASE:-dev-${COMMIT:0:10}} -X ${BUILDINFO}.Commit=${COMMIT} -X ${BUILDINFO}.ProtocolVersion=1"
# Only a release is held to the server's minimum version (and told to update).
[ -z "${PAPERBOAT_RELEASE:-}" ] || STAMP="${STAMP} -X ${BUILDINFO}.Distribution=official"
# The local access domain servers of people's own have by default, like the server images' (server/deploy/Dockerfile).
LOCAL_DOMAIN="${PAPERBOAT_DEFAULT_LOCAL_ACCESS_DOMAIN:-}"
if [ -n "${PAPERBOAT_RELEASE:-}${LOCAL_DOMAIN}" ] && ! [[ "${LOCAL_DOMAIN}" =~ ^[a-z0-9-]+(\.[a-z0-9-]+)+$ ]]; then
  echo "[build-core] PAPERBOAT_DEFAULT_LOCAL_ACCESS_DOMAIN is required for a release and must be a DNS name" >&2
  exit 1
fi
STAMP="${STAMP} -X ${BUILDINFO}.DefaultLocalAccessDomain=${LOCAL_DOMAIN}"

mkdir -p "$(dirname "${OUT}")"
cd "${REPO_DIR}/cli"
go install "golang.org/x/mobile/cmd/gomobile@${GOMOBILE_VERSION}"
go install "golang.org/x/mobile/cmd/gobind@${GOMOBILE_VERSION}"
export PATH="$(go env GOPATH)/bin:${PATH}"
gomobile init
# gobind's generated code imports golang.org/x/mobile/bind, which pb itself never needs: add it for this build only.
cp go.mod go.mod.build-core && cp go.sum go.sum.build-core
trap 'mv go.mod.build-core go.mod; mv go.sum.build-core go.sum' EXIT
go get "golang.org/x/mobile@${GOMOBILE_VERSION}"
gomobile bind \
  -target android/arm64,android/amd64 \
  -androidapi 26 \
  -javapkg cloud.paperboat.core \
  -ldflags "-checklinkname=0 ${STAMP} -extldflags=-Wl,-z,max-page-size=16384" \
  -o "${OUT}" \
  ./mobile
go run github.com/pinksaucepasta/paperboat/shared/notices/gen -goos android -goarch arm64 -extra 'upstream/licenses/*' \
  -o "${REPO_DIR}/mobile/assets/licenses/go.txt" ./mobile
echo "[build-core] wrote ${OUT}"
