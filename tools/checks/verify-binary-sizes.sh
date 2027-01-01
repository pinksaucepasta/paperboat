#!/bin/sh
# usage: tools/checks/verify-binary-sizes.sh cli|server   (cli: with the release LDFLAGS in the environment)
# Builds every platform of <module>/tools/binary-size-baseline.tsv and refuses unreviewed growth.
set -eu

module=${1:?module}
case $module in
  cli) name=pb package=./cmd/pb ldflags=${LDFLAGS:?LDFLAGS is required for cli} ;;
  server) name=paperboat-server package=./ee/cmd/paperboat-server ldflags='-s -w' ;;
  *) echo "verify-binary-sizes.sh: no baseline for module $module" >&2; exit 2 ;;
esac
cd "$(dirname -- "$0")/../../$module"
baseline=tools/binary-size-baseline.tsv
test -f "$baseline" || { echo "binary size baseline is missing: $module/$baseline" >&2; exit 1; }
output=$(mktemp -d "${TMPDIR:-/tmp}/paperboat-binary-size.XXXXXX")
trap 'rm -rf "$output"' EXIT HUP INT TERM

tab=$(printf '\t')
while IFS="$tab" read -r platform architecture baseline_bytes; do
  case "$platform" in ''|'#'*) continue ;; esac
  case "$baseline_bytes" in ''|*[!0-9]*)
    echo "invalid binary size baseline for $platform/$architecture: $baseline_bytes" >&2
    exit 1
    ;;
  esac

  artifact=$output/$name-$platform-$architecture
  CGO_ENABLED=0 GOOS=$platform GOARCH=$architecture GOTOOLCHAIN=local SOURCE_DATE_EPOCH=0 \
    go build -buildvcs=false -trimpath -ldflags "$ldflags" -o "$artifact" "$package"
  actual_bytes=$(wc -c < "$artifact" | tr -d ' ')
  growth_bytes=$((actual_bytes - baseline_bytes))
  if test "$growth_bytes" -gt 1048576 && \
    awk -v actual="$actual_bytes" -v baseline="$baseline_bytes" \
      'BEGIN { exit !((actual - baseline) * 100 > baseline * 5) }'; then
    echo "$name $platform/$architecture grew from $baseline_bytes to $actual_bytes bytes" >&2
    echo "growth exceeds both 1 MiB and 5%; update the reviewed baseline with package/dependency attribution" >&2
    exit 1
  fi
  printf '%s %s/%s: %s bytes\n' "$name" "$platform" "$architecture" "$actual_bytes"
done < "$baseline"
