#!/usr/bin/env bash
# One Linux job (or several) of .circleci/config.yml on CircleCI, narrowed: what tools/ci-test.sh runs for a Linux module. The steps are tools/ci-job.sh.
#   tools/circle-test.sh [module...] [-run PATTERN] [-count N] [-p PACKAGES]
#   tools/circle-test.sh cli -run TestX        # vet + go test -race for cli, narrowed
#   tools/circle-test.sh server -run 'TestTeams'   # server incl. its PostgreSQL suites (a postgres:17 container on the machine)
#   tools/circle-test.sh cli -p "./internal/auth ./internal/config"  # one shard's packages (extras run only unsharded)
#   tools/circle-test.sh cli --shard 2 --shards 5           # the same shard computed on the CI machine (long lists stay out of the API call)
#   tools/circle-test.sh cli --lint                         # gofmt, vet, policy checks and extras only (the shards run the tests)
#   tools/circle-test.sh console               # everything; --shard 1..4 --shards 4: its parts at the same time
#   tools/circle-test.sh helper --shard 3 --shards 5         # one of the helper's five parts; what each holds: helper_extras in tools/ci-job.sh
#   tools/circle-test.sh console admin -run loading [-p <page>]  # what pages show while they load (loading-report: every look, with pictures)
#   tools/circle-test.sh visual -run <before>..<after> [-p <page>]  # what looks different in console and admin (artifact ci-output/visual)
#   tools/circle-test.sh                       # every Linux job (the full suite is tools/ci-test.sh with no argument)
#   tools/circle-test.sh dev                   # make dev and make start from the first start to the reset
# Modules: shared cli relay edge helper server console admin smoke policy e2e e2e-multi, scim (the team directory against other programs), and release (tools/release-rehearsal.sh: the whole
# release deploy on a throwaway machine; only when named: run it for every change to deploy/ or tools/probe/ and before each release).
# prepush is the job tools/hooks/pre-push starts (build, vet and lint of a push, and its generated files). CIRCLE_TEST_COMMIT is the pushed commit and CIRCLE_TEST_PLAN a
# file with its plan: it travels in the ci/ branch as .pb-prepush-plan.json, since a pipeline parameter takes only short values (HTTP 400).
# Only committed work is tested (HEAD, or CIRCLE_TEST_COMMIT). One CircleCI pipeline per module, all started at once (up to 30 jobs run together).
# HEAD is pushed to a throwaway branch ci/<worktree>-<sha>-<time> (no build here, "[skip ci]") that is deleted at the end; the
# pipeline runs the tested commit's .circleci/config.yml (CircleCI requires config and checkout refs to match)
# and checks out the ci branch, so its ci/circleci statuses land on that throwaway ci commit, never on main's head (#112).
# Prints a pass/fail line and duration per module and the failing tests; the full log of each module is in the file named at the end.
# The CircleCI token (~/.config/circleci/token) is handed to curl on stdin and never printed.
set -euo pipefail

usage() { sed -n '2,18p' "$0" | sed 's/^# \{0,1\}//' >&2; exit 2; }

modules=() run="" count=1 packages="" lint="" shard="" shards=""
while [ $# -gt 0 ]; do
  case $1 in
    -run | --run) [ $# -ge 2 ] || usage; run=$2; shift 2 ;;
    -count | --count) [ $# -ge 2 ] || usage; count=$2; shift 2 ;;
    -p | --packages) [ $# -ge 2 ] || usage; packages=$2; shift 2 ;;
    --lint) lint=1; shift ;;
    --shard) [ $# -ge 2 ] || usage; shard=$2; shift 2 ;;
    --shards) [ $# -ge 2 ] || usage; shards=$2; shift 2 ;;
    -h | --help) usage ;;
    shared | cli | relay | edge | helper | server | scim | console | admin | smoke | policy | e2e | e2e-multi | dev | core-web | release | skew | visual | prepush) modules+=("$1"); shift ;;
    *) echo "circle-test: unknown argument '$1'" >&2; usage ;;
  esac
done
[ ${#modules[@]} -gt 0 ] || modules=(shared cli relay edge helper server console admin smoke policy e2e)

root=$(git rev-parse --show-toplevel)
cd "$root"
conf=${CIRCLEPOOL_CONFIG_DIR:-$HOME/.config/paperboat-dev}
token=$HOME/.config/circleci/token
for f in "$conf/circlepool.project" "$conf/circlepool.definition" "$token"; do
  [ -s "$f" ] || { echo "circle-test: missing $f" >&2; exit 2; }
done
project=$(head -n1 "$conf/circlepool.project") definition=$(head -n1 "$conf/circlepool.definition")
tested=$(git rev-parse --verify "${CIRCLE_TEST_COMMIT:-HEAD}^{commit}") || exit 2
if [ -z "${CIRCLE_TEST_COMMIT:-}" ] && [ -n "$(git status --porcelain --untracked-files=no)" ]; then
  echo "circle-test: note: uncommitted changes are NOT tested (only HEAD $(git rev-parse --short HEAD))" >&2
fi

api() { # api PATH [JSON body]: the token goes to curl on stdin, not on a command line
  printf 'header = "Circle-Token: %s"\n' "$(cat "$token")" |
    curl -sS --fail-with-body --retry 3 --retry-all-errors -K - ${2:+-H 'Content-Type: application/json' -d "$2"} "https://circleci.com/api/v2/$1"
}

worktree=$(printf %s "${root##*/}" | tr -c 'A-Za-z0-9._-' _)
sha=$(git rev-parse --short "$tested")
branch="ci/$worktree-$sha-$(date +%H%M%S)-$$"
logdir=${TMPDIR:-/tmp}/circle-test-$sha-$$; mkdir -p "$logdir"
finished=0
trap '[ $finished = 1 ] && git push -q --no-verify origin --delete "$branch" >/dev/null 2>&1 || echo "circle-test: kept $branch (its pipelines may still run); delete it by hand" >&2' EXIT

tree=$tested^{tree}
if [ -n "${CIRCLE_TEST_PLAN:-}" ]; then # the plan file joins the tested tree through a scratch index
  export GIT_INDEX_FILE=$logdir/plan-index
  git read-tree "$tested" && git update-index --add --cacheinfo "100644,$(git hash-object -w "$CIRCLE_TEST_PLAN"),.pb-prepush-plan.json" &&
    tree=$(git write-tree) || { echo "circle-test: could not add the plan to the ci commit" >&2; exit 1; }
  unset GIT_INDEX_FILE
fi
commit=$(git commit-tree "$tree" -p "$tested" -m "circle-test $worktree $sha [skip ci]")
push_err=$(git push -q --no-verify origin "$commit:refs/heads/$branch" 2>&1) ||
  { sleep 5; push_err=$(git push -q --no-verify origin "$commit:refs/heads/$branch" 2>&1); } ||
  { echo "circle-test: could not push the ci branch $branch: $push_err" >&2; finished=0; exit 1; }

declare -A pipeline job state started workflow
link() { # link PIPELINE_ID [PATH]: the CircleCI page of a pipeline (or of a job inside it)
  api "pipeline/$1" | jq -r --arg s "${2:-}" '"https://app.circleci.com/pipelines/\(.project_slug)/\(.number)\($s)"'
}
start_epoch=$SECONDS
for m in "${modules[@]}"; do
  body=$(jq -nc --arg d "$definition" --arg b "$branch" --arg m "$m" --arg r "$run" --arg c "$count" --arg p "$packages" --arg l "$lint" --arg s "$shard" --arg ss "$shards" \
    '{definition_id:$d, config:{branch:$b}, checkout:{branch:$b}, parameters:{module:$m, run:$r, count:$c, ref:$b, packages:$p, lint:$l, shard:$s, shards:$ss}}')
  pipeline[$m]=$(api "project/$project/pipeline/run" "$body" | jq -er .id) ||
    { echo "circle-test: could not start the $m pipeline" >&2; exit 1; }
done
echo "circle-test: ${modules[*]}${run:+ -run $run}${packages:+ -p $packages}${lint:+ --lint}${shard:+ --shard $shard}${shards:+ --shards $shards} at $sha on $branch" >&2
for m in "${modules[@]}"; do echo "circle-test: $m pipeline: $(link "${pipeline[$m]}" || echo unknown)" >&2; done

# Poll until every module's workflow has ended (60 min of job time plus its queue; 90 min in all, like ci-test).
pending=("${modules[@]}") deadline=$((SECONDS + 5400))
while [ ${#pending[@]} -gt 0 ]; do
  [ $SECONDS -lt $deadline ] || { echo "circle-test: gave up waiting after 90 min for: ${pending[*]}" >&2; exit 1; }
  next=()
  for m in "${pending[@]}"; do
    # The config's `setup` workflow continues into the job's own: it counts only when it failed, never as the job's success.
    wf=$(api "pipeline/${pipeline[$m]}/workflow" 2>/dev/null | jq -c '[(.items[]? | select(.name != "setup")),
      (.items[]? | select(.name == "setup" and (.status | IN("failed", "error", "canceled", "unauthorized"))))][0] // empty') || wf=""
    st=$(jq -r '.status // empty' <<<"$wf")
    case $st in
      "" | running | on_hold | not_run | failing) next+=("$m") ;;
      *) state[$m]=$st; workflow[$m]=$(jq -r .id <<<"$wf"); job[$m]=$(api "workflow/$(jq -r .id <<<"$wf")/job" | jq -c '.items[0]')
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
  url=""; [ -z "$n" ] || url=$(link "${pipeline[$m]}" "/workflows/${workflow[$m]}/jobs/$n" || true)
  printf '%s\t%s\t%s\t%s\n' "$m" "${state[$m]}" "$dur" "$url"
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
