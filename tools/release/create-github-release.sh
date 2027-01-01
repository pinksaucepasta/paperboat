#!/usr/bin/env bash
# Creates the draft release of the tag, unless it exists; refuses a tag that moved.
# usage (a release workflow step, from cli/): bash ../tools/release/create-github-release.sh
# env: RELEASE_VERSION RELEASE_SOURCE_SHA PAPERBOAT_GITHUB_REPOSITORY GH_TOKEN
set -euo pipefail
# Recheck after qualification: a tag changed during the builds must
# never publish these bytes under a different source identity.
remote_commit=$(git ls-remote origin "refs/tags/$RELEASE_VERSION" "refs/tags/$RELEASE_VERSION^{}" | awk '$2 ~ /\^\{\}$/ { peeled=$1 } $2 !~ /\^\{\}$/ { commit=$1 } END { print peeled ? peeled : commit }')
test "$remote_commit" = "$RELEASE_SOURCE_SHA" || { echo 'Release tag changed during qualification.' >&2; exit 1; }
if ! gh release view "$RELEASE_VERSION" --repo "$PAPERBOAT_GITHUB_REPOSITORY" >/dev/null 2>&1; then
  gh release create "$RELEASE_VERSION" --repo "$PAPERBOAT_GITHUB_REPOSITORY" --verify-tag --title "Paperboat $RELEASE_VERSION" --notes "$(awk '/^## /{n++} n==1' ../CHANGELOG.md)" --draft --latest=false
fi
