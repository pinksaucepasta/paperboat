#!/usr/bin/env bash
# Websocket survival check: a websocket through a real edge must survive a dead carrier and an edge restart (check.py).
#
#   tools/ws-survival-check/run.sh HOST [REV] [-- check.py options]
#
# HOST is a Linux pool runner (as for tools/remote-test.sh: docker, Go, passwordless sudo; ports 80/443 free). REV
# (default HEAD) is the commit built and checked; the check itself always comes from this checkout, so a fix branch
# without it can be checked too. Logs are copied to ~/.cache/pb-ws-survival/<sha>-<time>/ (PB_WS_OUT overrides).
# Exit: 0 pass, 1 an echo was lost or the websocket closed, 2 the check did not run.
set -euo pipefail
[ $# -ge 1 ] || { sed -n 2,10p "$0" >&2; exit 2; }
tools=$(cd "$(dirname "$0")/.." && pwd)
root=$(git -C "$tools" rev-parse --show-toplevel)
cd "$root"
alias=$1
shift
rev=HEAD
if [ $# -gt 0 ] && [ "$1" != -- ]; then rev=$1; shift; fi
[ "${1:-}" != -- ] || shift
case $alias in oracle* | *anvit* | *eu-1* | *us-west*) echo "ws-survival-check: pool runners only, not $alias" >&2; exit 2 ;; esac
host=$(python3 "$tools/device-smoke/dev_targets.py" ssh "$alias")
full=$(git rev-parse --verify "$rev^{commit}")
sha=$(git rev-parse --short "$full")
out=${PB_WS_OUT:-$HOME/.cache/pb-ws-survival/$sha-$(date -u +%Y%m%dT%H%M%SZ)}
mkdir -p "$out"

. "$tools/runner-board.sh"
export PB_RUN_MIN=${PB_RUN_MIN:-30}
board_guard "ws-survival-check $sha" "$alias" "$host"
stage=$(mktemp -d "${TMPDIR:-/tmp}/pb-ws-survival.XXXXXX")
trap 'rm -rf "$stage"; board_release' EXIT
git archive "$full" -- . ':!console' ':!marketing' | tar x -C "$stage"
rm -rf "$stage/tools/ws-survival-check"
cp -R "$tools/ws-survival-check" "$stage/tools/ws-survival-check"
rm -rf "$stage/tools/ws-survival-check/__pycache__"

ssh -o BatchMode=yes "$host" 'mkdir -p pb-ws-survival/tree pb-ws-survival/out'
rsync -az --checksum --delete -e 'ssh -o BatchMode=yes' "$stage"/ "$host:pb-ws-survival/tree/"

quoted=
[ $# = 0 ] || printf -v quoted ' %q' "$@"
rc=0
ssh -o BatchMode=yes -o ServerAliveInterval=30 -o ServerAliveCountMax=6 "$host" \
  "flock -n \$HOME/pb-ws-survival/lock bash -s -- $full$quoted" <<'REMOTE' || rc=$?
set -uo pipefail
sha=$1
shift
for toolcache in "$HOME"/hostedtoolcache/go/1.27.4/*/bin; do [ -d "$toolcache" ] && PATH=$toolcache:$PATH; done
export PATH=$HOME/.local/go1.27.4/bin:$HOME/go-sdk-1.27.4/bin:$PATH GOTOOLCHAIN=local GOCACHE=$HOME/.cache/go-build-ws-survival
rm -rf "$HOME/pb-ws-survival/out" && mkdir -p "$HOME/pb-ws-survival/out"
cd "$HOME/pb-ws-survival/tree" && exec python3 -u tools/ws-survival-check/check.py --out "$HOME/pb-ws-survival/out" --sha "$sha" "$@"
REMOTE
# The work directory holds the run's keys and binaries; only the logs come back.
rsync -az --exclude work/ -e 'ssh -o BatchMode=yes' "$host:pb-ws-survival/out/" "$out/" || echo "ws-survival-check: could not copy logs" >&2
echo "ws-survival-check: sha=$sha host=$alias rc=$rc logs=$out"
exit "$rc"
