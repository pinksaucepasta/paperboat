#!/usr/bin/env bash
# Rename the package cli/internal/hostruntime/hostdproto to hostchildproto: it is the protocol between paperboatd and
# its host child, and no hostd unit exists any more. Deterministic and idempotent, no compile step:
#   tools/rename-hostdproto.sh        (from anywhere in the checkout; changes the working tree, commits nothing)
# It moves the directory with git mv, rewrites the whole word hostdproto in every tracked Go file (import paths,
# package clauses, qualified names, comments) and in the text lists that name the package, then gofmts the Go files
# it changed. A second run finds nothing to do and changes nothing.
set -euo pipefail
root=$(git rev-parse --show-toplevel)
cd "$root"
old=cli/internal/hostruntime/hostdproto
new=cli/internal/hostruntime/hostchildproto

if [ -d "$old" ]; then
	[ ! -e "$new" ] || { echo "rename-hostdproto: both $old and $new exist; resolve by hand" >&2; exit 1; }
	git mv "$old" "$new"
fi

# Whole word only: hostdprotoX or xhostdproto stay as they are.
rewrite() { perl -pi -e 's/\bhostdproto\b/hostchildproto/g' "$@"; }

mapfile -t gofiles < <(git ls-files -z -- '*.go' | xargs -0 grep -lw hostdproto -- 2>/dev/null || true)
if [ ${#gofiles[@]} -gt 0 ]; then
	rewrite "${gofiles[@]}"
	gofmt=$("$root/tools/go-ensure.sh")/gofmt
	"$gofmt" -w "${gofiles[@]}" # import blocks re-sort under the new name
fi

# Text lists that name the package. The sorted ones stay sorted (byte order, as tools/error-words.py writes them).
for f in tools/ci-shard-weights.json tools/skip-baseline.txt .github/workflows/test.yml; do
	if [ -f "$f" ] && grep -qw hostdproto "$f"; then rewrite "$f"; fi
done
for f in shared/redact/gopackages.txt shared/redact/errorwords.txt; do
	if [ -f "$f" ] && grep -qw hostdproto "$f"; then
		rewrite "$f"
		LC_ALL=C sort -u -o "$f" "$f"
	fi
done

if left=$(git grep -lw hostdproto -- '*.go' 'tools/*.json' 'tools/*.txt' 'shared/redact/*.txt' 2>/dev/null); then
	echo "rename-hostdproto: still named in:" >&2
	echo "$left" >&2
	exit 1
fi
echo "rename-hostdproto: done ($new)"
