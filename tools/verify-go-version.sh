#!/usr/bin/env bash
# One Go release for the whole repo: .go-version is the only place it is chosen. Fails when a go.mod, go.work, Dockerfile or doc
# line that names a Go release says another one, or when a go.mod pins a toolchain of its own. Run by tools/gate.sh and the policy job.
set -euo pipefail
cd "$(dirname "$0")/.."
want=$(tr -d ' \t\r\n' < .go-version)
[[ $want =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || { echo "go-version: .go-version holds '$want', want a release like 1.27.5" >&2; exit 1; }
bad=0
fail() { echo "go-version: $1 (want $want from .go-version)" >&2; bad=1; }
for f in $(git ls-files go.work '*/go.mod' go.mod); do
  v=$(awk '$1 == "go" { print $2; exit }' "$f")
  [ "$v" = "$want" ] || fail "$f says go $v"
  ! grep -q '^toolchain ' "$f" || fail "$f pins its own toolchain"
done
# golang:<v>-... image tags, ARG GO_VERSION=<v>, `go <v>` written by a Dockerfile, `-toolchain go<v>` in release docs
while IFS=: read -r f n line; do
  for v in $(grep -oE 'golang:[0-9]+\.[0-9]+\.[0-9]+|GO_VERSION=[0-9]+\.[0-9]+\.[0-9]+|-toolchain go[0-9]+\.[0-9]+\.[0-9]+|printf .go [0-9]+\.[0-9]+\.[0-9]+' <<<"$line" | grep -oE '[0-9]+\.[0-9]+\.[0-9]+$'); do
    [ "$v" = "$want" ] || fail "$f:$n says $v"
  done
done < <(git grep -nE 'golang:[0-9]|GO_VERSION=[0-9]|-toolchain go[0-9]|printf .go [0-9]' -- ':!*_test.go' ':!tools/verify-go-version.sh' ':!CHECKLIST.md' | sed -E 's/^([^:]+):([0-9]+):/\1:\2:/')
# every Makefile reads the release from go.mod, never its own copy
! git grep -nE '^GO_VERSION *:?= *[0-9]' -- '*Makefile' || fail "a Makefile keeps its own Go version"
# workflows take Go from .go-version or go.mod, never a literal
! git grep -nE 'go-version: *[0-9]' -- .github || fail "a workflow names a literal Go version"
exit $bad
