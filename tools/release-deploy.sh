#!/bin/sh
# Deploys a release tag from this host (oracle: it is on the tailnet) and, only when deploy/release.py exits 0,
# starts the publish run of the Release workflow. Nothing in GitHub ever connects to our hosts.
#
# Usage: tools/release-deploy.sh <release tag>      (run from a checkout of origin/main; needs gh, git, ssh, python3)
#   PAPERBOAT_RELEASE_CONFIG  the release.json (default ~/.config/paperboat-release/release.json)
#
# 1. The tag's push run of release.yml must be green (builds, images, CI verdict, rehearsal, skew gate): it is waited
#    for, then required to have succeeded on exactly the tag's commit.
# 2. deploy/release.py runs with that run's images (ghcr, by tag) and its pb-linux-* artifacts. A red step rolls
#    back by itself and stops everything here (exit code of release.py).
# 3. On exit 0: a GitHub Deployment for the tag is recorded (best effort), then the publish run is dispatched
#    (action=release, release_tag, qualification_run = the tag-push run). The publish run verifies every public
#    endpoint reports the tag's commit before it publishes anything, so dispatching it again is always safe:
#      gh workflow run release.yml --ref main -f action=release -f release_tag=<tag> -f qualification_run=<run>
set -eu
[ $# -eq 1 ] || { echo "usage: $0 <release tag>" >&2; exit 64; }
tag=$1
here=$(cd "$(dirname "$0")/.." && pwd)
"$here/tools/release-version.sh" validate-format "$tag"
config=${PAPERBOAT_RELEASE_CONFIG:-$HOME/.config/paperboat-release/release.json}
[ -s "$config" ] || { echo "release-deploy: missing $config" >&2; exit 2; }
command -v gh >/dev/null || { echo "release-deploy: gh is required" >&2; exit 2; }

repo=$(gh repo view --json nameWithOwner -q .nameWithOwner)
image_repo=$(printf %s "$repo" | tr '[:upper:]' '[:lower:]')
git -C "$here" fetch -q origin main "refs/tags/$tag:refs/tags/$tag"
sha=$(git -C "$here" rev-parse "refs/tags/$tag^{commit}")
git -C "$here" merge-base --is-ancestor "$sha" origin/main || { echo "release-deploy: $tag is not on origin/main" >&2; exit 2; }

run=$(gh run list --repo "$repo" --workflow release.yml --event push --branch "$tag" --limit 10 --json databaseId,headSha \
  --jq "[.[] | select(.headSha == \"$sha\")][0].databaseId // empty")
[ -n "$run" ] || { echo "release-deploy: no tag-push run of release.yml for $tag at $sha (is the tag pushed?)" >&2; exit 1; }
echo "release-deploy: tag $tag = $sha, push run $run"
gh run watch "$run" --repo "$repo" --interval 30 >/dev/null 2>&1 || true
conclusion=$(gh run view "$run" --repo "$repo" --json status,conclusion --jq '.status + ":" + .conclusion')
[ "$conclusion" = "completed:success" ] || { echo "release-deploy: the tag-push run $run is $conclusion, not completed:success; fix it first (nothing was deployed)" >&2; exit 1; }

work=$(mktemp -d)
registry_host=$(python3 -I -c 'import json,sys; print(json.load(open(sys.argv[1]))["server_host"])' "$config")
trap 'ssh -o BatchMode=yes "$registry_host" "docker logout ghcr.io" >/dev/null 2>&1 || true; rm -rf "$work"' EXIT
mkdir "$work/pb"
for arch in amd64 arm64; do
  gh run download "$run" --repo "$repo" -n "paperboat-candidate-product-linux-$arch" -D "$work/pb"
done
# The server image is private: the server host pulls it with this host's GitHub login for the length of the deploy.
gh auth token | ssh -o BatchMode=yes "$registry_host" "docker login ghcr.io -u '$(gh api user -q .login)' --password-stdin" >/dev/null

rc=0
python3 "$here/deploy/release.py" --config "$config" --commit "$sha" \
  --server-image "ghcr.io/$image_repo/server:$tag" --relay-image "ghcr.io/$image_repo/relay:$tag" \
  --edge-image "ghcr.io/$image_repo/edge:$tag" --pb-dir "$work/pb" || rc=$?
if [ "$rc" -ne 0 ]; then
  echo "release-deploy: deploy/release.py exited $rc; the publish run was NOT started" >&2
  exit "$rc"
fi

# A GitHub Deployment record of the tag (best effort: it never gates anything).
dep=$(printf '{"ref":"%s","environment":"production","auto_merge":false,"required_contexts":[],"description":"deploy/release.py %s"}' "$sha" "$tag" |
  gh api "repos/$repo/deployments" --input - --jq .id 2>/dev/null) &&
  gh api "repos/$repo/deployments/$dep/statuses" -f state=success -f description="deploy/release.py exited 0" >/dev/null 2>&1 ||
  echo "release-deploy: note: the GitHub Deployment record was not written" >&2

gh workflow run release.yml --repo "$repo" --ref main -f action=release -f release_tag="$tag" -f qualification_run="$run"
echo "release-deploy: deployed $tag; publish run dispatched (qualification run $run)"
