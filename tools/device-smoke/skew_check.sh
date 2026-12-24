#!/usr/bin/env bash
# Skew check (release gate): the previous release's pb, edge, relay and pbh against a server built from HEAD.
# TestE2ECore in skew mode (server/ee/e2e, PAPERBOAT_E2E_PREVIOUS): machines on the previous pb pair with
# the HEAD server through the previous edge and relay; every core (pair, exec, ssh, send), edge (tunnel, temporary tunnel)
# and team path runs; then the edge, relay and each machine's pb move to HEAD in place and everything runs again.
# Runs on a Linux host with Docker and PostgreSQL: the host is the second argument, else $SKEW_HOST, else the
# skew_host of tools/device-smoke/targets.json.
#   tools/device-smoke/skew_check.sh [previous-ref] [host]
#   tools/device-smoke/skew_check.sh --preflight <host>  # only check the specified host
# previous-ref is any git ref (a release tag, or origin/main before the first release exists).
# The previous console and admin panel are checked by contract: what they read and send against this server's API document
# (tools/api_compat.py).
# Then the schema stage: the previous release's server and e2e on a database migrated to HEAD (expand/contract:
# a rollback after migrations must work; see deploy/README.md "Migrations and rollback"). SKEW_CHECK_ONLY=schema
# runs only that stage.
# SKEW_CHECK_PUBLISH=1 records the result as the commit status paperboat/skew-check on HEAD, which release.yml
# requires before it publishes a release of that commit: run it on the exact release commit (the tag).
# pb, edge, relay, pbh and the self-host harness are all built from previous-ref's source on the host.
set -euo pipefail
root=$(git rev-parse --show-toplevel)
cd "$root"
preflight() {
# Fail fast on the host problems that held earlier runs: no docker or database, a clash on the edge's 80/443, a full disk.
ssh -o BatchMode=yes "$1" bash -s <<'PREFLIGHT' || { echo "skew-check: host is not ready for the e2e (see above); nothing was run" >&2; exit 1; }
fail() { echo "skew-check preflight: $*" >&2; exit 1; }
docker info >/dev/null 2>&1 || fail "docker is not running or not usable by $USER"
[ -s "$HOME/.pb-test-pg-dsn" ] || fail "$HOME/.pb-test-pg-dsn is missing: the e2e needs a PostgreSQL DSN there"
base=$(cat "$HOME/.pb-test-pg-dsn")
psql "${base%%lane_test*}postgres?sslmode=disable" -qtAc 'select 1' >/dev/null 2>&1 || fail "PostgreSQL does not answer on the DSN in ~/.pb-test-pg-dsn"
gw=$(docker network inspect bridge -f '{{(index .IPAM.Config 0).Gateway}}') || fail "docker has no bridge network"
busy=$(ss -ltunH | awk -v gw="$gw" '$5 ~ ("^(" gw "|0\\.0\\.0\\.0|\\*|\\[::\\]):(80|443)$") {print $1, $5}')
[ -z "$busy" ] || fail "port 80/443 is taken on the docker bridge $gw (the e2e edge needs both): $busy"
[ "$(df --output=avail -BG / | tail -n1 | tr -dc 0-9)" -ge 20 ] || fail "less than 20 GB free on /: $(df -h --output=avail / | tail -n1)"
PREFLIGHT
}
targets=$root/tools/device-smoke/dev_targets.py
if [ "${1:-}" = --preflight ]; then
  [ "$#" -eq 2 ] || { echo 'skew-check: --preflight requires an SSH host' >&2; exit 2; }
  host=$(python3 "$targets" ssh "$2")
  preflight "$host"
  exit
fi
prev=${1:-$(gh release view --json tagName -q .tagName)} host=${2:-${SKEW_HOST:-}}
[ -n "$host" ] || host=$(python3 "$targets" skew_host)
if [ -n "$host" ]; then host=$(python3 "$targets" ssh "$host"); fi
[ -n "$host" ] || { echo "skew-check: no Linux host: pass one as the second argument or set SKEW_HOST" >&2; exit 2; }
preflight "$host"
git fetch -q origin --tags
prev_sha=$(git rev-parse --verify "$prev^{commit}")
arch=$(ssh -o BatchMode=yes "$host" uname -m | sed 's/x86_64/amd64/;s/aarch64/arm64/')
stage=$(mktemp -d)
# The run's logs live on the runner: copy them into results/diagnostics before the runner is stopped.
keep_logs() {
  [ -n "${dest:-}" ] && [ -n "${host:-}" ] || return 0
  keep=$root/tools/device-smoke/results/diagnostics/skew-$worktree
  mkdir -p "$keep" && rsync -az -e 'ssh -o BatchMode=yes' --include='*.log' --exclude='*' "$host:$dest/" "$keep/" || echo "skew-check: could not copy the logs from $host:$dest" >&2
}
trap 'keep_logs; rm -rf "$stage"' EXIT
mkdir -p "$stage/head" "$stage/previous-src" "$stage/previous"
git archive HEAD -- . ':!console' ':!marketing' ':!admin' | tar x -C "$stage/head"
git archive "$prev_sha" -- . ':!console' ':!marketing' ':!admin' | tar x -C "$stage/previous-src"
worktree=$(printf %s "${root##*/}" | tr -c 'A-Za-z0-9._-' _)
dest="pb-skew/$worktree"
echo "skew-check: $prev ${prev_sha:0:9} ($arch) vs HEAD $(git rev-parse --short HEAD) on $host" >&2
ssh -o BatchMode=yes "$host" "mkdir -p '$dest' \$HOME/pb-remote-test"
rsync -az --delete -e 'ssh -o BatchMode=yes' "$stage"/ "$host:$dest/"
sha=$(git rev-parse HEAD)
set +e
ssh -o BatchMode=yes -o ServerAliveInterval=30 "$host" \
  "GITHUB_SHA=$sha PREV_SHA=$prev_sha SKEW_CHECK_ONLY=${SKEW_CHECK_ONLY:-} flock -w 7200 \$HOME/pb-remote-test/host.lock bash -s -- $dest" < "$root/tools/device-smoke/skew_run.sh"
rc=$?
set -e
if [ "${SKEW_CHECK_PUBLISH:-}" = 1 ]; then
  # Per pair: deploy/gated-deploy.py rolls a migrated server back to previous-ref only when this is success.
  state=failure
  { [ "$rc" = 0 ] || [ "$rc" = 4 ]; } && state=success
  gh api "repos/{owner}/{repo}/statuses/$sha" -f state="$state" -f context="paperboat/schema-skew/${prev_sha:0:12}" \
    -f description="previous server $prev on this commit's migrated schema" >/dev/null
  [ "${SKEW_CHECK_ONLY:-}" != schema ] || exit "$rc"
  state=failure
  [ "$rc" = 0 ] && state=success
  gh api "repos/{owner}/{repo}/statuses/$sha" -f state="$state" -f context=paperboat/skew-check \
    -f description="previous release $prev against this commit's server, then updated to it" >/dev/null
fi
exit "$rc"
