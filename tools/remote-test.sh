#!/usr/bin/env bash
# Run one module's Go tests for the committed HEAD on a spare VM instead of the shared build host.
#   tools/remote-test.sh <host> <module> [go test args...]
#   tools/remote-test.sh <host> prepush <plan>   (for tools/hooks/pre-push: go build and vet of commit PB_REMOTE_REV)
# The host is an SSH destination or an alias in the local development target configuration.
# Use a Linux host with Go, gcc, and passwordless sudo for CLI system fixtures. A host with
# ~/.pb-test-pg-dsn runs PostgreSQL suites in separate databases. Each host runs one job at a time. A
# host on the runner board is refused unless you hold its lock (runner take; tools/runner-board.sh).
# Only committed files are synced, and GITHUB_SHA identifies the source revision. Tests run through
# tools/testwrapper.py: a failed test runs again alone (up to 10 times); a test that then passes is flaky and the run passes, one that never passes fails it.
set -euo pipefail

usage() { sed -n '2,10p' "$0" | sed 's/^# \{0,1\}//' >&2; exit 2; }
[ $# -ge 2 ] || usage
host=$1 module=$2
shift 2
case $module in shared | cli | relay | edge | helper | server | prepush) ;; *) echo "remote-test: unknown module '$module'" >&2; usage ;; esac

# Helpers come from this script's directory: the pre-push hook may run it for a checkout with older tools.
tools=$(cd "$(dirname "$0")" && pwd)
root=$(git rev-parse --show-toplevel)
cd "$root"
alias=$host
host=$(python3 "$tools/device-smoke/dev_targets.py" ssh "$host")
# server, edge, relay and helper ship and test on Linux only; a macOS host runs cli and shared (as win-remote-test.sh does).
case $module in cli | shared) ;; *)
  os=$(ssh -o BatchMode=yes -o ConnectTimeout=15 "$host" uname -s) || { echo "remote-test: cannot reach $host" >&2; exit 2; }
  if [ "$os" = Darwin ]; then
    echo "remote-test: $module is Linux-only; macOS runs cli and shared only" >&2
    exit 2
  fi ;;
esac
rev=HEAD
if [ "$module" = prepush ]; then
  [ $# = 1 ] || usage
  rev=${PB_REMOTE_REV:-HEAD}
fi
full=$(git rev-parse --verify "$rev^{commit}")
sha=$(git rev-parse --short "$full")
if [ "$module" != prepush ]; then
  [ -d "$module" ] || { echo "remote-test: no $module/ in $root" >&2; exit 2; }
  if [ -n "$(git status --porcelain --untracked-files=no)" ]; then
    echo "remote-test: note: uncommitted changes are NOT tested (only HEAD $sha)" >&2
  fi
  wanted_pkg=0
  for a in "$@"; do case $a in ./* | ...) wanted_pkg=1 ;; esac; done
  [ "$wanted_pkg" = 1 ] || set -- "$@" ./...
fi

# One sync tree per worktree, so two worktrees never overwrite each other's sources; this script
# serializes against itself per worktree and host. A push check has its own tree, apart from test runs.
worktree=$(printf %s "${root##*/}" | tr -c 'A-Za-z0-9._-' _)
[ "$module" != prepush ] || worktree=$worktree-prepush
exec 8>"${TMPDIR:-/tmp}/pb-remote-test-$host-$worktree.lock"
flock 8
. "$tools/runner-board.sh"
[ "$module" != prepush ] || board_may_take=1 # the pre-push hook picks a free host itself
# How long this run may take (minutes): the guard refuses a host that ends within that plus 20. Set PB_RUN_MIN to
# what it really takes.
if [ -z "${PB_RUN_MIN:-}" ]; then
  case "$module $*" in prepush*) PB_RUN_MIN=15 ;; *' -run'*) PB_RUN_MIN=20 ;; cli\ * | server\ *) PB_RUN_MIN=60 ;; *) PB_RUN_MIN=30 ;; esac
fi
export PB_RUN_MIN
board_guard "remote-test: $worktree $module $sha" "$alias" "$host"
trap board_release EXIT

stage=$(mktemp -d "${TMPDIR:-/tmp}/pb-remote-test.XXXXXX")
trap 'rm -rf "$stage"; board_release' EXIT
git archive "$full" -- . ':!console' ':!marketing' | tar x -C "$stage"
# The checker is this checkout's hook, never the pushed commit's: an old copy there would check nothing.
[ "$module" != prepush ] || cp "$tools/hooks/pre-push" "$stage/.pb-prepush-check"
# The Go every host runs comes from this checkout's .go-version, through this checkout's tools/go-ensure.sh (an older pushed commit has neither).
cp "$tools/go-ensure.sh" "$stage/.pb-go-ensure.sh"
go_version=$(tr -d ' \t\r\n' < "$tools/../.go-version")

echo "remote-test: syncing $sha to $host:pb-remote-test/$worktree" >&2
ssh -o BatchMode=yes "$host" "mkdir -p pb-remote-test/$worktree"
rsync -az --checksum --delete -e 'ssh -o BatchMode=yes' "$stage"/ "$host:pb-remote-test/$worktree/"

# The quoted heredoc is the remote script; arguments are passed as positional parameters (no re-parsing).
if [ "$module" = prepush ]; then
  echo "remote-test: $host: go build and vet of $sha" >&2
else
  echo "remote-test: $host: go test -p 2 $* ($module)" >&2
fi
printf -v quoted ' %q' "$@"
# Not exec: the EXIT trap releases the board lock. The script ends with this command's status.
# A non-zero status always prints one line saying what died: 255 is ssh itself (connection lost), 2 is a usage or
# flag error or a test binary panic, 1 is a test failure. Callers that capture the output (tools/linux-ci.py)
# otherwise see an empty log for a run that failed before go test printed anything.
rc=0
ssh -o BatchMode=yes -o ServerAliveInterval=30 -o ServerAliveCountMax=3 "$host" \
  "cap=; systemctl --user show-environment >/dev/null 2>&1 && cap='systemd-run --user --scope -q -p MemoryMax=60%'; lock='flock -w 3600'; command -v flock >/dev/null || lock='lockf -t 3600'; GITHUB_SHA=$full GO_VERSION=$go_version \$cap \$lock \$HOME/pb-remote-test/host.lock bash -s -- $module $worktree$quoted" <<'REMOTE' || rc=$?
set -euo pipefail
umask 022 # a host default of 002 makes every t.TempDir group-writable, which the daemon socket check refuses
module=$1 worktree=$2
shift 2
if [ "$module" = cli ] && ! sudo -n true 2>/dev/null; then
  echo "remote-test: warning: $(hostname) has no passwordless sudo; cli root-updater and isolated-filesystem tests will fail here, run cli on tools/ci-test.sh or a host with passwordless sudo" >&2
fi
# Exactly the repo's Go (GO_VERSION from .go-version), cached per host in ~/.local/go<version>; a different Go on the host fails here, loudly.
gobin=$(bash "$HOME/pb-remote-test/$worktree/.pb-go-ensure.sh") || exit 1
export PATH=$gobin:$PATH GOTOOLCHAIN=local
if [ "$module" = prepush ]; then
  # One cache for every lane's push checks, so they stay warm on a host.
  export GOCACHE=$HOME/.cache/go-build-prepush
  cd "$HOME/pb-remote-test/$worktree"
  go version
  exec nice python3 .pb-prepush-check --check-tree "$@"
fi
# Keep each job’s build cache separate from other jobs and the host default.
export GOCACHE=$HOME/.cache/go-build-$worktree
# A -race run holds several times its plain memory, and these hosts have ~1.6 GB under a 60% cap that kills the whole
# run with its ssh session: tests that scale by memory read this limit (datacarrier's default-streams test); CI sets none.
# Two packages at once under -race on such a host also starve each other (edgehttp's 1,100-handshake test timed out
# dialling 3 of 3 times on pbvm3 while another package ran): one package at a time below 4 GB.
parallel=2
case " $* " in *" -race "*)
  export PB_TEST_MAX_STREAMS=1024
  [ "$(awk '/^MemTotal:/ {print int($2/1048576)}' /proc/meminfo 2>/dev/null || echo 99)" -ge 4 ] || parallel=1 ;;
esac
cd "$HOME/pb-remote-test/$worktree/$module"
go version
wrapper=$HOME/pb-remote-test/$worktree/tools/testwrapper.py
# A host with ~/.pb-test-pg-dsn runs PostgreSQL suites like CI: each package gets its own fresh database.
case $module in server | edge | helper) ;; *) exec nice python3 "$wrapper" go test -p "$parallel" "$@" ;; esac # no database suites elsewhere
[ -f "$HOME/.pb-test-pg-dsn" ] || exec nice python3 "$wrapper" go test -p "$parallel" "$@"
# One go test run: tools/pg-test-exec.sh (git archive ships tools/) gives each package a fresh database, packages in parallel.
PAPERBOAT_TEST_DATABASE_DSN=$(cat "$HOME/.pb-test-pg-dsn") exec nice python3 "$wrapper" go test -p "$parallel" -exec "$HOME/pb-remote-test/$worktree/tools/pg-test-exec.sh" "$@"
REMOTE
if [ "$rc" -ne 0 ]; then
  echo "remote-test: FAILED rc=$rc module=$module host=$host sha=$sha args:$quoted" >&2
  [ "$rc" -ne 255 ] || echo "remote-test: rc=255 means the ssh session itself ended (host out of memory or unreachable); check 'journalctl -k | grep -i oom' on $host" >&2
fi
exit "$rc"
