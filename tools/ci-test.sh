#!/usr/bin/env bash
# Run the tests of the committed HEAD on CI instead of this machine. Every Linux job runs on CircleCI (.circleci/config.yml), macOS and
# Windows on GitHub (.github/workflows/test.yml); both call tools/ci-job.sh. "Everything passed" is the `CI` check of test.yml, which waits for
# the CircleCI jobs of the same commit.
#   tools/ci-test.sh                           # the full suite: CircleCI and GitHub on one commit, both must be green
#   tools/ci-test.sh platform                  # shared and cli on macOS and Windows (GitHub)
#   tools/ci-test.sh server -run 'TestTeams'   # a Linux job alone on CircleCI, narrowed (-run, -count): tools/circle-test.sh
#   tools/ci-test.sh cli -run TestX -count 5   # repeat each matching test 5 times (flake check)
# Linux jobs: shared cli relay edge helper server console admin smoke policy e2e e2e-multi. server and edge also run their PostgreSQL suites
# against a throwaway postgres:17. Only committed work is tested. The script pushes HEAD to a throwaway branch ci/<worktree>-<sha>-<time>
# (never main), waits, prints a pass/fail line and duration per job plus the failing tests, and deletes the branch. Exit status 0 only if all pass.
set -euo pipefail

usage() { sed -n '2,12p' "$0" | sed 's/^# \{0,1\}//' >&2; exit 2; }

args=("$@") modules=() run="" count=1 full=""
while [ $# -gt 0 ]; do
  case $1 in
    -run | --run) [ $# -ge 2 ] || usage; run=$2; shift 2 ;;
    -count | --count) [ $# -ge 2 ] || usage; count=$2; shift 2 ;;
    -h | --help) usage ;;
    shared | cli | relay | edge | helper | server | console | admin | smoke | policy | e2e | e2e-multi | platform) modules+=("$1"); shift ;;
    *) echo "ci-test: unknown argument '$1'" >&2; usage ;;
  esac
done

# A Linux job runs on CircleCI alone (circle-test.sh); the platform jobs and the full suite run here.
if [ ${#modules[@]} -eq 0 ]; then
  [ -z "$run" ] && [ "$count" = 1 ] || { echo "ci-test: -run and -count need a module" >&2; exit 2; }
  full=1
elif [ "${modules[0]}" != platform ]; then
  exec "$(dirname "$0")/circle-test.sh" "${args[@]}"
elif [ ${#modules[@]} -gt 1 ]; then
  echo "ci-test: platform runs alone: run the Linux jobs in a second call" >&2; exit 2
fi

root=$(git rev-parse --show-toplevel)
cd "$root"
command -v gh >/dev/null || { echo "ci-test: gh is required" >&2; exit 2; }
workflow=$(python3 tools/device-smoke/dev_targets.py ci_workflow)
workflow=${workflow:-test.yml}
git cat-file -e "HEAD:.github/workflows/$workflow" 2>/dev/null ||
  { echo "ci-test: the configured workflow is missing from HEAD" >&2; exit 2; }
if [ -n "$(git status --porcelain --untracked-files=no)" ]; then
  echo "ci-test: note: uncommitted changes are NOT tested (only HEAD $(git rev-parse --short HEAD))" >&2
fi

worktree=$(printf %s "${root##*/}" | tr -c 'A-Za-z0-9._-' _)
sha=$(git rev-parse --short HEAD)
branch="ci/$worktree-$sha-$(date +%H%M%S)-$$"

# A ci branch is deleted only once no run on it is queued or in progress: deleting it under a queued run
# wasted that run (2026-11-05, GitHub took longer than this script waited to list a dispatched run).
# Unknown (the API call failed) keeps the branch too. Only the branch this invocation created is ever
# deleted: other ci/<worktree>-* branches belong to concurrent runs (package-shard dispatches of tools/ci-shards.py) that still use them.
active_runs() {
  gh run list --workflow "$workflow" --branch "$1" --json status --jq '[.[] | select(.status != "completed")] | length' 2>/dev/null ||
    echo unknown
}
remove_branch() {
  local active
  active=$(active_runs "$1")
  if [ "$active" = 0 ]; then
    git push -q --no-verify origin --delete "$1" >/dev/null 2>&1 || true
  else
    echo "ci-test: kept $1: its run is not finished ($active active); delete it by hand once the run ends" >&2
  fi
}
trap 'remove_branch "$branch"' EXIT

# Branches of runs killed before their trap ran (reboot, SIGKILL) are never swept by name or pid: delete a
# ci/* branch of any worktree only when its last commit is older than 24 h and no run on it is queued or in progress.
sweep_old_branches() {
  local cutoff=$(($(date +%s) - 86400)) sha ref when
  # Never fetch the branches: --depth made the shared repo shallow for every worktree (2026-11-11). ls-remote + API only.
  while read -r sha ref; do
    when=$(gh api "repos/{owner}/{repo}/commits/$sha" --jq '.commit.committer.date | fromdate' 2>/dev/null) || continue
    [ "$when" -lt "$cutoff" ] && remove_branch "${ref#refs/heads/}"
  done < <(git ls-remote origin 'refs/heads/ci/*')
}
sweep_old_branches || true

# Same tree as HEAD in a child commit whose message skips the push-triggered run: the dispatch below
# is the only run, and it carries the module/-run inputs.
# A narrowed run gets only its dispatch ("[skip ci]"); the full suite is started by the push itself, on both CI services.
suffix=" [skip ci]"; [ -z "$full" ] || suffix=" (full suite)"
# The first parent is where the branch left main: on top of a HEAD that GitHub already has, the push changes no
# file, and the workflow's paths filter then starts no run without saying so.
commit=$(git commit-tree "HEAD^{tree}" -p "$(git merge-base HEAD origin/main)" -p HEAD -m "ci-test $worktree $sha$suffix")
# Retry once (GitHub sometimes refuses a push for a moment) and show git's own error if it still fails.
push_err=$(git push -q --no-verify origin "$commit:refs/heads/$branch" 2>&1) ||
  { sleep 5; push_err=$(git push -q --no-verify origin "$commit:refs/heads/$branch" 2>&1); } ||
  { echo "ci-test: could not push the ci branch $branch: $push_err" >&2; exit 1; }

event=push
if [ -z "$full" ]; then event=workflow_dispatch; gh workflow run "$workflow" --ref "$branch" -f "run=$run" -f "count=$count"; fi

# GitHub can take minutes to list a dispatched run when its queue is long: look for 15 min, one API call
# every 30 s (the 5000/h budget is shared by every worktree), and survive a failed call.
id=""
for attempt in $(seq 30); do
  sleep 30
  id=$(gh run list --workflow "$workflow" --branch "$branch" --event "$event" -L1 \
    --json databaseId --jq '.[0].databaseId // empty' 2>/dev/null) || id=""
  [ -n "$id" ] && break
done
[ -n "$id" ] || { echo "ci-test: GitHub listed no run for $branch within 15 min" >&2; exit 1; }
url=$(gh run view "$id" --json url --jq .url)
echo "ci-test: ${modules[*]:-the full suite}${run:+ -run $run} at $sha: $url" >&2

# Poll (no screen refresh), printing a line whenever a job finishes.
seen=""
deadline=$((SECONDS + 10800))
while :; do
  # A failed poll (GitHub API rate limit, network) must not exit: the EXIT trap would delete the branch and
  # cancel the run being watched. Retry within the deadline instead.
  state=$(gh run view "$id" --json status,jobs) || {
    [ $SECONDS -lt $deadline ] || { echo "ci-test: gave up waiting after 180 min: $url" >&2; exit 1; }
    echo "ci-test: polling the run failed; retrying in 180 s" >&2; sleep 180; continue; }
  for line in $(jq -r '.jobs[] | select(.status == "completed") | "\(.name | gsub(" "; "_"))=\(.conclusion)"' <<<"$state"); do
    case $seen in *"|$line|"*) ;; *) seen="$seen|$line|"; echo "ci-test: ${line%%=*}: ${line#*=}" | tr _ ' ' >&2 ;; esac
  done
  [ "$(jq -r .status <<<"$state")" = completed ] && break
  [ $SECONDS -lt $deadline ] || { echo "ci-test: gave up waiting after 180 min: $url" >&2; exit 1; }
  sleep 120  # one GitHub API call per run per 2 min: ~20 worktrees poll at once and 5000/h is shared (hit 11-05)
done

for attempt in $(seq 30); do
  final=$(gh run view "$id" --json conclusion,jobs) && break
  [ "$attempt" -lt 30 ] || { echo "ci-test: could not read the result: $url" >&2; exit 1; }
  echo "ci-test: reading the result failed; retrying in 60 s" >&2; sleep 60
done
echo
jq -r '.jobs[] | select(.name != "Plan" and .conclusion != "skipped") | [.name, (.conclusion // .status),
  (if .completedAt and .startedAt then ((.completedAt | fromdate) - (.startedAt | fromdate)) else 0 end | "\(. / 60 | floor)m\(. % 60)s")] | @tsv' <<<"$final" |
  column -t -s "$(printf '\t')"
conclusion=$(jq -r .conclusion <<<"$final")
# The full suite's verdict is its CI job: a job that passed on the second account (ci_second_account.py) leaves the run itself cancelled.
[ -z "$full" ] || conclusion=$(jq -r '[.jobs[] | select(.name == "CI") | .conclusion][0] // .conclusion' <<<"$final")
if [ "$conclusion" != success ]; then
  echo
  echo "failing tests and packages:"
  log=$(mktemp "${TMPDIR:-/tmp}/ci-test-$id.XXXXXX.log")
  gh run view "$id" --log-failed >"$log" 2>&1 || true
  grep -E -- '--- FAIL|^[^	]*	[^	]*	[^ ]+ FAIL|panic:|DATA RACE|\[build failed\]|##\[error\]' "$log" |
    sed -E 's/^([^	]*)	[^	]*	[^ ]+ /\1: /' | head -60 || true
  echo "full failed-job log: $log"
fi
if [ -n "$full" ]; then # the CircleCI side of the same commit, as the CI job saw it
  echo; echo "CircleCI jobs:"
  gh api "repos/{owner}/{repo}/commits/$commit/status" --jq '.statuses[] | select(.context | startswith("ci/circleci")) | [.context, .state] | @tsv' |
    column -t -s "$(printf '\t')" || true
fi
echo
echo "ci-test: $conclusion ($url)"
[ "$conclusion" = success ]
