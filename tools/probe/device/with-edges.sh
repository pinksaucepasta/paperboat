#!/bin/sh
# with-edges.sh CMD...: runs CMD with CANARY_EDGES = the address of every edge node the status Worker lists (status_report.py --edges), so a
# region enrolled in the admin panel is probed by its own address from its first run and nobody keeps an address list by hand. A set
# CANARY_EDGES wins. No list is a failed run (probe.sh skips its edge steps when the list is empty, which must never pass silently).
set -u
here=$(cd "$(dirname "$0")" && pwd)
sr=$here/status_report.py; [ -f "$sr" ] || sr=$here/tools/probe/status_report.py
[ -n "${CANARY_EDGES:-}" ] || CANARY_EDGES=$(python3 "$sr" --edges) || exit 1
export CANARY_EDGES
exec "$@"
