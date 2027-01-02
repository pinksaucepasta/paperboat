#!/bin/sh
# usage: tools/checks/verify-unused-shared.sh
#
# shared/ is a library, so verify-static-analysis.sh cannot tell which of its functions are unused. This looks at it from every
# program and test of every module; a function none of them reaches on any platform is unused.
set -eu
cd "$(dirname -- "$0")/../.."
work=$(mktemp -d); trap 'rm -rf "$work"' EXIT
GOBIN=$work GOTOOLCHAIN=local go install golang.org/x/tools/cmd/deadcode@v0.50.0
# One program at a time and a small heap: cli alone takes 8 GB, all of them together more than the CI machine has. Unused is what no
# run reaches.
runs=0
for run in linux/amd64:cli linux/amd64:server linux/amd64:relay linux/amd64:edge linux/amd64:helper darwin/arm64:cli windows/amd64:cli; do
	target=${run%:*} out=$work/out.$runs runs=$((runs + 1))
	# deadcode exits 0 with findings; anything else is a load failure.
	GOOS=${target%/*} GOARCH=${target#*/} GOTOOLCHAIN=local GOGC=40 "$work/deadcode" -test -filter 'paperboat/shared' "./${run#*:}/..." ./shared/... >"$out"
	sed -i 's/:[0-9]*:[0-9]*:/:/' "$out"
	sort -u -o "$out" "$out"
done
found=$(sort "$work"/out.* | uniq -c | awk -v runs="$runs" '$1 == runs { sub(/^ *[0-9]+ /, ""); print }')
[ -z "$found" ] || { echo "$found" >&2; exit 1; }
