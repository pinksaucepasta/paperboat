#!/usr/bin/env bash
# The nightly checks (.github/workflows/nightly.yml), too slow for every push:
#   fuzz      every `func Fuzz` target of every module, FUZZTIME (default 60s) each, from its seeds and the corpus in
#             testdata/fuzz. A failing input is written there by go test and copied to $NIGHTLY_OUT: commit it with the fix.
#   topology  server/internal/testtopology (build tag topology): throwaway Docker networks and containers, packet loss
#             (tc netem) and blocked UDP (iptables). Needs Docker; runs through tools/ci/testwrapper.py.
#
#   tools/ci/nightly.sh [fuzz] [topology]   (default both)
# Every target and check runs even after a failure; the exit status is 1 if any failed.
set -uo pipefail

usage() { sed -n '2,10p' "$0" | sed 's/^# \{0,1\}//' >&2; exit 2; }
FUZZTIME=${FUZZTIME:-60s}
[[ $FUZZTIME =~ ^[0-9]+(s|m|x)$ ]] || { echo "nightly: FUZZTIME must be like 60s, 5m or 1000x" >&2; exit 2; }

for part in "$@"; do case $part in fuzz | topology) ;; *) usage ;; esac; done
[ $# -gt 0 ] || set -- fuzz topology

root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"

out=${NIGHTLY_OUT:-$(mktemp -d "${TMPDIR:-/tmp}/pb-nightly-out.XXXXXX")}
mkdir -p "$out"
failures=()
results=()

fuzz() {
  local module file dir name marker found=0 start status
  marker=$(mktemp)
  # Found by source, not listed here: a new target runs from its first night.
  while IFS=: read -r file name; do
    found=$((found + 1))
    module=${file%%/*}
    dir=${file#*/}
    dir=./$(dirname "$dir")
    echo
    echo "=== fuzz $module $dir $name ($FUZZTIME)"
    start=$SECONDS
    touch "$marker"
    if (cd "$module" && nice go test -run '^$' -fuzz "^${name}\$" -fuzztime "$FUZZTIME" -timeout 20m "$dir"); then
      status=ok
    else
      status=FAIL
      failures+=("fuzz $module $dir $name")
      # The input go test just wrote, kept with its path in the tree.
      find "$module/${dir#./}/testdata/fuzz/$name" -type f -newer "$marker" 2>/dev/null |
        while read -r input; do mkdir -p "$out/corpus/$(dirname "$input")" && cp "$input" "$out/corpus/$input"; done
    fi
    results+=("$status  fuzz $module $dir $name ($((SECONDS - start)) s)")
  done < <(grep -rE --include='*_test.go' '^func Fuzz[A-Za-z0-9_]*\(' shared cli relay edge helper server |
    sed -E 's/^([^:]+):func (Fuzz[A-Za-z0-9_]*)\(.*/\1:\2/' | sort)
  rm -f "$marker"
  [ "$found" -gt 0 ] || { failures+=("fuzz: no targets found"); results+=("FAIL  fuzz: no targets found"); }
}

topology() {
  local log=$out/topology.log status=ok name start=$SECONDS
  echo
  echo "=== topology server/internal/testtopology"
  # tc netem runs in a container but needs the host's module, which some cloud kernels ship in linux-modules-extra.
  if ! sudo -n modprobe sch_netem 2>/dev/null && command -v apt-get >/dev/null && sudo -n true 2>/dev/null; then
    sudo apt-get update -qq && sudo apt-get install -y -qq "linux-modules-extra-$(uname -r)" && sudo modprobe sch_netem ||
      echo "nightly: could not load sch_netem; the fault injection test will say if it needs it" >&2
  fi
  (cd server && PAPERBOAT_TOPOLOGY_TEST=1 nice python3 "$root/tools/ci/testwrapper.py" --save "$out/topology.jsonl" \
    go test -tags=topology -count=1 -v -timeout 10m ./internal/testtopology) 2>&1 | tee "$log"
  [ "${PIPESTATUS[0]}" = 0 ] || status=FAIL
  # A skipped test exits 0: both Docker tests must have passed.
  for name in TestConcurrentScopesOwnAndCleanOnlyTheirResources TestNetworkFaultInjectionAffectsOwnedUDPAndRecovers; do
    grep -q -- "--- PASS: $name " "$log" || { echo "nightly: $name did not pass (skipped or never ran)" >&2; status=FAIL; }
  done
  [ "$status" = ok ] || failures+=("topology server/internal/testtopology")
  results+=("$status  topology server/internal/testtopology ($((SECONDS - start)) s)")
}

for part in "$@"; do "$part"; done

echo
echo "=== nightly results (failing fuzz inputs, if any: $out/corpus)"
printf '%s\n' "${results[@]}"
[ -z "${GITHUB_STEP_SUMMARY:-}" ] || { echo '```'; printf '%s\n' "${results[@]}"; echo '```'; } >> "$GITHUB_STEP_SUMMARY"
[ ${#failures[@]} -eq 0 ] || { echo "nightly: FAIL (${#failures[@]})"; exit 1; }
echo "nightly: PASS"
