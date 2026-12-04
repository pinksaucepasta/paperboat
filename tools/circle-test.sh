#!/usr/bin/env bash
# Like tools/ci-test.sh (same arguments, output and exit status), but on CircleCI's free Linux machines instead of GitHub's queue.
#   tools/circle-test.sh [module...] [-run PATTERN] [-count N]
#   tools/circle-test.sh cli -run TestX        # vet + go test -race for cli, narrowed
#   tools/circle-test.sh server -run 'TestTeams'   # server incl. its PostgreSQL suites (a postgres:17 container on the machine)
#   tools/circle-test.sh console               # bun run check
#   tools/circle-test.sh                       # every module, the console and the admin panel
# Modules: shared cli relay edge helper server console admin smoke e2e, and release (tools/release-rehearsal.sh: the whole
# release deploy on a throwaway machine; only when named: run it for every change to deploy/ or tools/probe/ and before
# each release). Only committed work is tested. One CircleCI pipeline per
# module, all started at once (up to 30 jobs run together). The steps are tools/circle-job.sh, a copy of the GitHub `test` workflow.
# HEAD is pushed to a throwaway branch ci/<worktree>-<sha>-<time> (no build here, "[skip ci]") that is deleted at the end; the
# pipeline itself runs the .circleci/config.yml of main and its job fetches the ci branch (CIRCLE_TEST_CONFIG_BRANCH=self uses the tested commit's config, to change the job).
# Prints a pass/fail line and duration per module and the failing tests; the full log of each module is in the file named at the end.
# The CircleCI token (~/.config/circleci/token) is handed to curl on stdin and never printed.
set -euo pipefail

usage() { sed -n '2,13p' "$0" | sed 's/^# \{0,1\}//' >&2; exit 2; }

modules=() run="" count=1
while [ $# -gt 0 ]; do
  case $1 in
    -run | --run) [ $# -ge 2 ] || usage; run=$2; shift 2 ;;
    -count | --count) [ $# -ge 2 ] || usage; count=$2; shift 2 ;;
    -h | --help) usage ;;
    shared | cli | relay | edge | helper | server | console | admin | smoke | e2e | release) modules+=("$1"); shift ;;
    *) echo "circle-test: unknown argument '$1'" >&2; usage ;;
  esac
done
[ ${#modules[@]} -gt 0 ] || modules=(shared cli relay edge helper server console admin smoke e2e)
case " ${modules[*]} " in *" e2e "*) [ -z "$run$count" ] || [ "$run$count" = 1 ] ||
  echo "circle-test: note: -run and -count do not apply to e2e (it runs TestE2ECore once)" >&2 ;; esac

root=$(git rev-parse --show-toplevel)
cd "$root"
conf=${CIRCLEPOOL_CONFIG_DIR:-$HOME/.config/paperboat-dev}
token=$HOME/.config/circleci/token
for f in "$conf/circlepool.project" "$conf/circlepool.definition" "$token"; do
  [ -s "$f" ] || { echo "circle-test: missing $f" >&2; exit 2; }
done
project=$(head -n1 "$conf/circlepool.project") definition=$(head -n1 "$conf/circlepool.definition")
config_branch=${CIRCLE_TEST_CONFIG_BRANCH:-main}
if [ -n "$(git status --porcelain --untracked-files=no)" ]; then
  echo "circle-test: note: uncommitted changes are NOT tested (only HEAD $(git rev-parse --short HEAD))" >&2
fi

api() { # api PATH [JSON body]: the token goes to curl on stdin, not on a command line
  printf 'header = "Circle-Token: %s"\n' "$(cat "$token")" |
    curl -sS --fail-with-body --retry 3 --retry-all-errors -K - ${2:+-H 'Content-Type: application/json' -d "$2"} "https://circleci.com/api/v2/$1"
}

worktree=$(printf %s "${root##*/}" | tr -c 'A-Za-z0-9._-' _)
sha=$(git rev-parse --short HEAD)
branch="ci/$worktree-$sha-$(date +%H%M%S)-$$"
logdir=${TMPDIR:-/tmp}/circle-test-$sha-$$; mkdir -p "$logdir"
finished=0
trap '[ $finished = 1 ] && git push -q --no-verify origin --delete "$branch" >/dev/null 2>&1 || echo "circle-test: kept $branch (its pipelines may still run); delete it by hand" >&2' EXIT

commit=$(git commit-tree "HEAD^{tree}" -p HEAD -m "circle-test $worktree $sha [skip ci]")
push_err=$(git push -q --no-verify origin "$commit:refs/heads/$branch" 2>&1) ||
  { sleep 5; push_err=$(git push -q --no-verify origin "$commit:refs/heads/$branch" 2>&1); } ||
  { echo "circle-test: could not push the ci branch $branch: $push_err" >&2; finished=0; exit 1; }

declare -A pipeline job state started
start_epoch=$SECONDS
[ "$config_branch" != self ] || config_branch=$branch
for m in "${modules[@]}"; do
  body=$(jq -nc --arg d "$definition" --arg cb "$config_branch" --arg b "$branch" --arg m "$m" --arg r "$run" --arg c "$count" \
    '{definition_id:$d, config:{branch:$cb}, checkout:{branch:$cb}, parameters:{module:$m, run:$r, count:$c, ref:$b}}')
  pipeline[$m]=$(api "project/$project/pipeline/run" "$body" | jq -er .id) ||
    { echo "circle-test: could not start the $m pipeline" >&2; exit 1; }
done
echo "circle-test: ${modules[*]}${run:+ -run $run} at $sha on $branch" >&2

# Poll until every module's workflow has ended (60 min of job time plus its queue; 90 min in all, like ci-test).
pending=("${modules[@]}") deadline=$((SECONDS + 5400))
while [ ${#pending[@]} -gt 0 ]; do
  [ $SECONDS -lt $deadline ] || { echo "circle-test: gave up waiting after 90 min for: ${pending[*]}" >&2; exit 1; }
  next=()
  for m in "${pending[@]}"; do
    wf=$(api "pipeline/${pipeline[$m]}/workflow" 2>/dev/null | jq -c '.items[0] // empty') || wf=""
    st=$(jq -r '.status // empty' <<<"$wf")
    case $st in
      "" | running | on_hold | not_run | failing) next+=("$m") ;;
      *) state[$m]=$st; job[$m]=$(api "workflow/$(jq -r .id <<<"$wf")/job" | jq -c '.items[0]')
         echo "circle-test: $m: $st" >&2 ;;
    esac
  done
  pending=("${next[@]}")
  [ ${#pending[@]} -eq 0 ] || sleep 10
done
finished=1

fetch_log() { # fetch_log JOBNUMBER FILE: every step's output, in order
  local steps; steps=$(printf 'header = "Circle-Token: %s"\n' "$(cat "$token")" |
    curl -sS --retry 3 -K - "https://circleci.com/api/v1.1/project/$project/$1") || return 1
  jq -r '.steps[] | select(.actions[0].has_output and (.actions[0].output_url // "") != "") | "\(.name)\t\(.actions[0].output_url)"' <<<"$steps" |
    while IFS=$'\t' read -r name url; do
      printf '\n==== %s ====\n' "$name"; curl -sS --retry 3 "$url" | jq -r '.[].message' 2>/dev/null || true
    done > "$2"
}

echo
failed=0
for m in "${modules[@]}"; do
  j=${job[$m]:-null} dur="-" n=""
  if [ "$j" != null ] && [ -n "$j" ]; then
    n=$(jq -r .job_number <<<"$j")
    a=$(jq -r '.started_at // empty' <<<"$j")
    # The workflow job list has no end time: the job's own record does.
    stop=$(printf 'header = "Circle-Token: %s"\n' "$(cat "$token")" | curl -sS -K - "https://circleci.com/api/v2/project/$project/job/$n" | jq -r '.stopped_at // empty')
    [ -z "$a" ] || [ -z "$stop" ] || { s=$(($(date -d "$stop" +%s) - $(date -d "$a" +%s))); dur="$((s / 60))m$((s % 60))s"; }
    fetch_log "$n" "$logdir/$m.log" || true
  fi
  printf '%s\t%s\t%s\n' "$m" "${state[$m]}" "$dur"
done | column -t -s "$(printf '\t')"
for m in "${modules[@]}"; do [ "${state[$m]}" = success ] || failed=1; done
if [ $failed = 1 ]; then
  echo
  echo "failing tests and packages:"
  for m in "${modules[@]}"; do
    [ "${state[$m]}" = success ] || [ ! -f "$logdir/$m.log" ] ||
      grep -E -- '--- FAIL|^FAIL|panic:|DATA RACE|\[build failed\]|error TS|Error:' "$logdir/$m.log" | sed "s/^/$m: /" | head -60 || true
  done
fi
echo
echo "circle-test: $([ $failed = 0 ] && echo success || echo failure) (logs: $logdir/<module>.log)"
[ $failed = 0 ]
