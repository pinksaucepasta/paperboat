#!/bin/sh
# with-edges.sh hands the command the edge addresses the Worker lists, lets a set CANARY_EDGES win, and fails the run when there is no list.
set -eu
here=$(cd "$(dirname "$0")" && pwd); w=$(mktemp -d); trap 'rm -rf "$w"' EXIT
cp "$here/with-edges.sh" "$w/"
printf 'import sys\nprint("10.0.0.1 10.0.0.2") if sys.argv[1:] == ["--edges"] else sys.exit(2)\n' >"$w/status_report.py"
[ "$("$w/with-edges.sh" sh -c 'echo $CANARY_EDGES')" = "10.0.0.1 10.0.0.2" ] || { echo FAIL listed; exit 1; }
[ "$(CANARY_EDGES=9.9.9.9 "$w/with-edges.sh" sh -c 'echo $CANARY_EDGES')" = 9.9.9.9 ] || { echo FAIL override; exit 1; }
printf 'import sys\nsys.exit(1)\n' >"$w/status_report.py"
! "$w/with-edges.sh" sh -c 'echo ran' >"$w/out" 2>&1 && ! grep -q ran "$w/out" || { echo FAIL no list must not run the command; exit 1; }
echo ok
