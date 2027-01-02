#!/bin/sh
# usage: tools/checks/verify-unused-shared.sh
#
# shared/ is a library, so verify-static-analysis.sh cannot tell which of its functions are unused. This looks at it from every
# program and test of every module; a function none of them reaches on any platform is unused.
set -eu
cd "$(dirname -- "$0")/../.."
work=$(mktemp -d); trap 'rm -rf "$work"' EXIT
GOBIN=$work GOTOOLCHAIN=local go install golang.org/x/tools/cmd/deadcode@v0.50.0
for target in linux/amd64 darwin/arm64 windows/amd64; do
	modules='./cli/... ./shared/...'
	[ "$target" != linux/amd64 ] || modules="$modules ./server/... ./relay/... ./edge/... ./helper/..."
	out=$work/out.${target%/*}
	# deadcode exits 0 with findings; anything else is a load failure.
	# shellcheck disable=SC2086 # the module list is deliberately word-split
	GOOS=${target%/*} GOARCH=${target#*/} GOTOOLCHAIN=local "$work/deadcode" -test -filter 'paperboat/shared' $modules >"$out"
	sed -i 's/:[0-9]*:[0-9]*:/:/' "$out"
	sort -u -o "$out" "$out"
done
found=$(sort "$work"/out.* | uniq -c | awk '$1 == 3 { sub(/^ *3 /, ""); print }')
[ -z "$found" ] || { echo "$found" >&2; exit 1; }
