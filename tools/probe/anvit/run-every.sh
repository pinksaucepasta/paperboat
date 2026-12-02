#!/bin/sh
# run-every.sh SECONDS CMD...: runs CMD at every multiple of SECONDS on the wall clock (what the host's OnCalendar timer did), never two
# at once, each run killed after SECONDS*3 so a hung run cannot stop the schedule. One line per run (start second, exit status, seconds)
# says when the probe last ran; CMD logs its own failures.
set -u
every=$1; shift
while :; do
  sleep $((every - $(date +%s) % every))
  start=$(date +%s)
  timeout $((every * 3)) "$@"
  echo "run-every: $(basename "$1") $(date -u -d @$start +%H:%M:%SZ) rc=$? $(($(date +%s) - start))s"
done
