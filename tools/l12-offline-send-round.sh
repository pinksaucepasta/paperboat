#!/bin/sh
# L12 rig: one real send-to-offline-machine round (G-58), on fresh pool hosts, for Linux, macOS and Windows recipients.
#
#   tools/l12-offline-send-round.sh <commit|origin/main> [--platforms linux,macos,windows] [--dry-run] [--name NAME]
#
# What it does: a scratch checkout of <commit> (tools/l12/g58_l12_offline_send.py copied in as e2e/suites/golden, id G-58
# added to its meta.IDS: the repo's e2e/ is never edited), then `python3 -m e2e run --tests G-58` from that checkout. The
# harness claims its own pool hosts at the start of each cell and releases them when the cell's cleanup ends (no standing
# runners, no keepers). One cell per platform = the recipient's platform; the sender is a Linux host of the teammate.
# Each cell: fresh owner + member accounts, a paid team, an S3 fixture as the team files bucket (--use-files), the
# recipient taken offline, `pb send` of four files (unicode name, empty, three parts, small) by the teammate, the
# recipient online + approve, arrival with names/sha256, and the leak checks (request row: manifest NULL and
# sealed_manifest set; no plaintext name or hash in that row, the recipient pending JSON, inbox/activity/audit/mail tables,
# server logs). Every leak check is an independent step: one run lists every leak.
#
# Final round (the merged build): <commit> must be on origin/main (the harness refuses anything else) AND deployed on the
# rehearsal server; the script compares /v1/server-version with <commit> and refuses a mismatch. The CLI is built from
# <commit> (E2E_BUILD_SOURCE=compile on an own build host / pool runner).
# --dry-run: fail-before evidence on today's main: no server-version check; the plaintext assertions are EXPECTED to FAIL.
#
# Output: $L12_OUT (default ~/e2e-night-2026-12-08/lanes/l12-rig)/runs/<name>/ (result.json, transcript.log, evidence/ per
# cell), logs/<name>.log (ends with EXIT=<code>), evidence/<tag>-<platform>.json (counts only, no content). Detached: the
# script returns at once; wait for `EXIT=` in the log.
set -eu
repo=$(cd "$(dirname "$0")/.." && pwd)
out=${L12_OUT:-$HOME/e2e-night-2026-12-08/lanes/l12-rig}
platforms=linux,macos,windows dry=0 name=
commit=${1:?usage: $0 <commit|origin/main> [--platforms a,b] [--dry-run] [--name NAME]}; shift
while [ $# -gt 0 ]; do
  case $1 in
    --platforms) platforms=${2:?}; shift 2 ;;
    --dry-run) dry=1; shift ;;
    --name) name=${2:?}; shift 2 ;;
    *) echo "unknown argument $1" >&2; exit 64 ;;
  esac
done
git -C "$repo" fetch -q origin main
full=$(git -C "$repo" rev-parse --verify -q "$commit^{commit}" || git -C "$repo" rev-parse --verify -q "origin/$commit^{commit}") \
  || { echo "$commit is not a commit in $repo"; exit 1; }
git -C "$repo" merge-base --is-ancestor "$full" refs/remotes/origin/main \
  || { echo "refused: $full is not on origin/main (e2e/fixtures/build.py only builds commits on origin/main)"; exit 1; }
short=$(echo "$full" | cut -c1-12)
[ -n "$name" ] || name=l12-$short-$(date -u +%H%M%S)
[ ! -e "$out/runs/$name" ] || { echo "$name exists"; exit 1; }
mkdir -p "$out/runs" "$out/logs" "$out/evidence" "$HOME/e2e-scratch"

work=$HOME/e2e-scratch/l12-$short
if [ ! -d "$work" ]; then git -C "$repo" worktree add -q --detach "$work" "$full"; fi
[ "$(git -C "$work" rev-parse HEAD)" = "$full" ] || { echo "$work is not at $full"; exit 1; }
cp "$repo/tools/l12/g58_l12_offline_send.py" "$work/e2e/suites/golden/g58_l12_offline_send.py"
grep -q '57, 58)' "$work/e2e/core/meta.py" || sed -i 's/51, 52, 54, 57)/51, 52, 54, 57, 58)/' "$work/e2e/core/meta.py"
grep -q '57, 58)' "$work/e2e/core/meta.py" || { echo "could not add G-58 to meta.IDS"; exit 1; }

# the nightly's pool settings, then this build
. "$HOME/e2e-night-2026-12-08/run-env.sh"
export E2E_BUILD_SHA=$full E2E_BUILD_SOURCE=${E2E_BUILD_SOURCE:-compile} L12_EVIDENCE_DIR=$out/evidence
# no static hosts (the shared list's format changes between trees) and no paid overflow runners: pool hosts only
[ -e "$out/static-hosts.tsv" ] || echo '# none: the round uses pool runners only' > "$out/static-hosts.tsv"
# own build hosts first: the linuxpool was full for 25 min (dry runs 2, 3). pbvm3 is one of our own hosts (CLAUDE.md rule 8);
# the harness only names pbvm2 and hermes, so the scratch copy (never the repo's e2e/) also allows it.
sed -i "s/^BUILD_HOSTS = ('pbvm2', 'hermes')/BUILD_HOSTS = ('pbvm2', 'pbvm3', 'hermes')/" "$work/e2e/fixtures/build.py"
grep -q "'pbvm3', 'hermes')" "$work/e2e/fixtures/build.py" || { echo "could not allow pbvm3 as build host"; exit 1; }
export E2E_BUILD_HOST=${E2E_BUILD_HOST_L12:-pbvm3,pbvm2,hermes}
export E2E_STATIC_HOSTS=${E2E_STATIC_HOSTS_L12:-$out/static-hosts.tsv} E2E_BLACKSMITH_MAX=${E2E_BLACKSMITH_MAX:-0}
cd "$work"
python3 -m e2e list 2>&1 | grep -q 'G-58' || { echo "G-58 does not load in $work (python3 -m e2e list)"; exit 1; }
"$HOME/bin/pb-rehearsal-ro" sql -c 'select 1' | grep -qx 1 || { echo "the read-only SQL tool does not answer"; exit 1; }
python3 -c 'from e2e.fixtures import s3_fixture; s3_fixture.settings()' \
  || { echo "the S3 fixture is not configured (E2E_S3_FIXTURE_HOST/NAME)"; exit 1; }
api=$(python3 -c 'from e2e.core import config; print(config.api_url())')
served=$(curl -fsS --max-time 20 "$api/v1/server-version" || true)
echo "server at $api says: $served"
if [ "$dry" = 0 ]; then
  echo "$served" | grep -q "$short" || { echo "refused: the server is not at $short (deploy it first, or use --dry-run for fail-before)"; exit 1; }
fi

echo "$full" > "$out/logs/$name.sha"
setsid nohup sh -c "nice -n 5 python3 -u -m e2e run --tests G-58 --platforms $platforms --copies 1 --run-dir $out/runs/$name > $out/logs/$name.log 2>&1; echo EXIT=\$? >> $out/logs/$name.log" >/dev/null 2>&1 &
echo "started $name at $full ($platforms): log $out/logs/$name.log (ends with EXIT=), run dir $out/runs/$name"
