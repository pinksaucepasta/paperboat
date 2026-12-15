#!/usr/bin/env bash
# Builds the Go core (cli/mobile) into android/app/libs/core.aar (gitignored) with gomobile.
# Skips with exit 0 while cli/mobile does not exist yet. gomobile is pinned (E8-versions.md).
set -euo pipefail

REPO_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
GOMOBILE_VERSION="v0.0.0-20261210021432-8278c22f72ca"
OUT="${REPO_DIR}/mobile/android/app/libs/core.aar"

if [[ ! -d "${REPO_DIR}/cli/mobile" ]]; then
  echo "[build-core] cli/mobile does not exist yet: skipping the Go core AAR"
  exit 0
fi

mkdir -p "$(dirname "${OUT}")"
cd "${REPO_DIR}/cli"
go install "golang.org/x/mobile/cmd/gomobile@${GOMOBILE_VERSION}"
go install "golang.org/x/mobile/cmd/gobind@${GOMOBILE_VERSION}"
export PATH="$(go env GOPATH)/bin:${PATH}"
gomobile init
gomobile bind \
  -target android/arm64,android/amd64,android/arm \
  -androidapi 26 \
  -javapkg cloud.paperboat.core \
  -ldflags "-checklinkname=0 -extldflags=-Wl,-z,max-page-size=16384" \
  -o "${OUT}" \
  ./mobile
echo "[build-core] wrote ${OUT}"
