#!/usr/bin/env bash
# Run a module's Go tests on Windows the way a normal user's session does. Run it from the module directory
# (cli or shared) in an INTERACTIVE session: a GitHub Actions step, or a terminal on a Windows machine.
# A raw SSH logon is a network session (no console, no pipes or child processes for some tests, git cannot create
# folders): its results are not signal.
#   env: PACKAGES (default ./...)  RUN (go test -run)  COUNT (default 1)  RACE (-race or empty)  EVENTS (dir for go test -json logs)
#        NATIVE=1 also runs the OpenSSH native qualification (installs the pinned OpenSSH package and PaperboatSshd machine-wide:
#        throwaway machines only, cli module only)
# The runner is an elevated administrator, so what a test creates is owned by Administrators, which the credential and
# lock checks refuse. win-test-exec runs each test binary with an unelevated token and a private TEMP/APPDATA root that
# token owns. The tests in elevated_tests.txt need Administrators/SYSTEM ownership and run second, elevated.
# Every failure is collected (nothing stops at the first); the exit status is 1 if any package or check failed.
set -uo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
PACKAGES=${PACKAGES:-./...} COUNT=${COUNT:-1} RACE=${RACE:-} RUN=${RUN:-}
EVENTS=${EVENTS:-${RUNNER_TEMP:-${TEMP:-/tmp}}/gotest-events}
mkdir -p "$EVENTS"
gobin=$("$root/tools/dev/go-ensure.sh") || exit 1 # exactly .go-version's Go (the hosted image's may be older)
export PATH=$gobin:$PATH GOTOOLCHAIN=local
rm -f "$EVENTS"/*.jsonl
[ -z "$RACE" ] || export CGO_ENABLED=1 # -race needs cgo and gcc (the hosted images ship mingw)

# A package list given by hand may name packages this OS excludes by build constraints,
# which go test refuses as "setup failed"; keep the packages that have tests here.
if [ "$PACKAGES" != "./..." ]; then
  PACKAGES=$(go list -e -f '{{if or .TestGoFiles .XTestGoFiles}}{{.ImportPath}}{{end}}' $PACKAGES) || { echo "go list failed: no test ran" >&2; exit 1; }
  [ -n "$PACKAGES" ] || [ -z "${SHARD:-}" ] || { echo "shard $SHARD of $SHARDS has no test packages" >&2; exit 1; }
  [ -n "$PACKAGES" ] || { echo "no test packages for Windows in this shard"; exit 0; }
fi

exec_dir=$(cygpath -m "$(mktemp -d)") # no spaces: go test -exec splits its value on spaces
trap 'rm -rf "$exec_dir"' EXIT
(cd "$root/cli" && go build -o "$exec_dir/win-test-exec.exe" ./tools/win-test-exec) || { echo "win-test-exec did not build"; exit 1; }

listed=$(grep -v '^#' "$root/cli/tools/win-test-exec/elevated_tests.txt" | grep .)
all_elevated=$(paste -sd'|' <<<"$listed")
# A narrowed run runs only the elevated tests it names (the top-level part of -run, before the first /).
elevated=$listed
[ -z "$RUN" ] || elevated=$(grep -E -- "${RUN%%/*}" <<<"$listed" || true)
[ "$(basename "$PWD")" = cli ] || elevated= # the list names cli tests

# go test through tools/ci/testwrapper.py (flaky handling); its events, reruns included, go to $EVENTS/NAME.jsonl.
wtest() {
  local name=$1
  shift
  python3 "$root/tools/ci/testwrapper.py" --save "$EVENTS/$name.jsonl" ${RUN:+--verbose} go test "$@"
}
status=0
wtest main $RACE -exec "$exec_dir/win-test-exec.exe" -skip "^($all_elevated)\$" -timeout 15m -count "$COUNT" \
  ${RUN:+-run "$RUN"} $PACKAGES || status=1
if [ -n "$elevated" ]; then
  wtest elevated $RACE -exec "$exec_dir/win-test-exec.exe -elevated" -run "^($(paste -sd'|' <<<"$elevated"))\$" \
    -timeout 15m -count "$COUNT" $PACKAGES || status=1
  # A renamed or deleted elevated test would make the second pass run nothing and look green.
  # A half of cli (SHARD) answers for the tests of its own packages.
  if [ -z "$RUN" ] && { [ "$PACKAGES" = "./..." ] || [ -n "${SHARD:-}" ]; }; then
    while read -r name; do
      file=$(git grep -lE "^func $name\(" -- '*_test.go' | head -n1)
      [ -z "$file" ] || [ "$PACKAGES" = "./..." ] || grep -q "/cli/$(dirname "$file")\$" <<<"$PACKAGES" || continue
      # one grep, no pipe: under pipefail, grep -q ending the pipe early made the writer die of SIGPIPE and a test that ran look like it never did
      grep -Eq "\"Action\":\"(pass|fail)\".*\"Test\":\"$name\"," "$EVENTS/elevated.jsonl" ||
        { echo "elevated test $name never ran: fix or remove it in cli/tools/win-test-exec/elevated_tests.txt"; status=1; }
    done <<<"$elevated"
  fi
fi

native='TestNativeProvisionAndService|TestNativeRepairStoppedService|TestNativeUninstallOwnership|TestNativeFirewallProfiles|TestNativeSCMCrashRecovery'
if [ -n "${NATIVE:-}" ] && [ "$(basename "$PWD")" = cli ]; then
  PAPERBOAT_WINDOWS_OPENSSH_NATIVE=1 wtest native $RACE -exec "$exec_dir/win-test-exec.exe -elevated" -run "^($native)\$" \
    -timeout 45m -count 1 ./internal/windowsopenssh || status=1
  for name in ${native//|/ }; do
    grep -Eq "\"Action\":\"(pass|fail)\".*\"Test\":\"$name\"," "$EVENTS/native.jsonl" ||
      { echo "native test $name never ran"; status=1; }
  done
fi

# What ran: counts and every skipped test (a skip is a test that did not run on Windows).
summary=$(python3 - "$EVENTS"/*.jsonl <<'PY'
import collections, json, sys
counts, skipped, broken = collections.Counter(), [], []
# A crashed test binary (fatal error, fault) prints only its own test: name the tests that ran before it in that process.
recent, running = collections.defaultdict(lambda: collections.deque(maxlen=40)), collections.defaultdict(dict)
for path in sys.argv[1:]:
    for line in open(path):
        try:
            event = json.loads(line)
        except ValueError:
            continue
        if not event.get('Test') and event.get('Action') == 'fail':
            broken.append(event['Package'].rsplit('/cli/', 1)[-1])
        package, test, action = event.get('Package', ''), event.get('Test'), event.get('Action')
        if test and action == 'run':
            running[package][test] = True
        if test and action in ('pass', 'fail', 'skip'):
            running[package].pop(test, None)
            recent[package].append('%s %s' % (action, test))
        if event.get('Test') and event.get('Action') in ('pass', 'fail', 'skip'):
            counts[event['Action']] += 1
            if event['Action'] == 'skip':
                skipped.append('%s %s' % (event['Package'].rsplit('/internal/', 1)[-1], event['Test']))
print('tests: %d passed, %d failed, %d skipped; failed packages: %s' % (counts['pass'], counts['fail'], counts['skip'], ' '.join(sorted(set(broken))) or 'none'))
print('\n'.join('skipped: ' + s for s in sorted(skipped)))
for package in sorted(set(p for p in running if running[p])):
    print('%s: unfinished at exit: %s' % (package, ' '.join(running[package])))
    print('\n'.join('  before it: ' + line for line in recent[package]))
PY
)
echo "$summary"
[ -z "${GITHUB_STEP_SUMMARY:-}" ] || echo "$summary" >> "$GITHUB_STEP_SUMMARY"
exit $status
