#!/bin/sh
# run-every.sh runs the command on the wall clock boundary, never overlapping, and goes on after a failing or hung run.
set -eu
here=$(cd "$(dirname "$0")" && pwd); out=$(mktemp)
trap 'rm -f "$out"' EXIT
timeout 7 "$here/run-every.sh" 2 sh -c 'echo run >>"$1"; exit 1' sh "$out" >/dev/null 2>&1 || true
runs=$(wc -l <"$out")
[ "$runs" -ge 2 ] && [ "$runs" -le 4 ] || { echo "expected 2-4 runs in 7 s at a 2 s schedule, got $runs"; exit 1; }
echo ok
