#!/usr/bin/env bash
# Temporary Windows test machines on GitHub-hosted runners (.github/workflows/winpool.yml), see README.md.
#
#   winpool.sh ondemand [HOURS]  one paid Blacksmith Windows runner (lease HOURS 1-3, default 2): `runner take --blacksmith`
#   winpool.sh destroy N         cancel the Blacksmith run behind machine N; does nothing to any other (`runner free`)
#   winpool.sh start N [HOURS]   start N machines (HOURS 1-5, default 2), wait until SSH answers, print their targets
#   winpool.sh keep N [HOURS]    keep N runners up while work needs them (HOURS default 5): start it with pools-keep.sh
#   winpool.sh list              machines whose tunnel is up, and who started them
#   winpool.sh ssh N [COMMAND]   SSH into machine N
#   winpool.sh stop N...           hand machines back (they stay up for the next lane; POOL_END=1 really ends one)
#   winpool.sh record N ID       remember a machine id paired on machine N (optional: revokes also find machines by name)
#   winpool.sh sweep             revoke the machine records of machines that are no longer up (keep runs it at its start and exit)
#
# Machine N is the SSH host winpool-N: administrator runneradmin, reached through the jump host's loopback port
# 22200+N with the key ~/.ssh/winpool_controller. Point the Windows checks at it with SMOKE_WINDOWS_SSH=winpool-N
# (and no SMOKE_WINDOWS_PASSWORD). "You" is your worktree (or WINPOOL_OWNER): every worktree starts its machines from this one
# controller, which is where the start lock and the owner records live.
set -euo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)

JUMP=${WINPOOL_JUMP:-$(python3 "$(dirname "$0")/dev_targets.py" pool_jump)}
[ -n "$JUMP" ] || { echo 'configure pool_jump in local development targets' >&2; exit 2; }
SLOTS=(1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 19 20 21 22 23 24 25 26 27 28 29 30)
MAX=${#SLOTS[@]}
KEEP_MAX=14 # 15-30 are Blacksmith on demand only
PORT_BASE=22200
CONF=$HOME/.ssh/winpool.conf
KNOWN=$HOME/.ssh/winpool_known_hosts
CLAIMS=$HOME/.ssh/winpool-claims # N: who started machine N
OWNER=${WINPOOL_OWNER:-$(git -C "$(dirname "$0")" rev-parse --show-toplevel)}

POOL=winpool
. "$HERE/pool_revoke.sh" # the end of a runner revokes its Paperboat machine records first
. "$HERE/pool_keep.sh"
. "$HERE/pool_ondemand.sh"
BLACKSMITH_LABEL=blacksmith-4vcpu-windows-2025 # GitHub's windows-latest has 4 vCPUs
SLOT_RE='([1-9]|[12][0-9]|30)'
# 15-30 are Blacksmith's alone (no GitHub-hosted runner is ever started there, `start` and keep never use them), so 16 can
# always be had at once; 13 and 14 are never keep's either, the rest are tried last
ONDEMAND_SLOTS='15 16 17 18 19 20 21 22 23 24 25 26 27 28 29 30 13 14 12 11 10 9 8 7 6 5 4 3 2 1'
ondemand_check() { :; }

die() { echo "winpool: $*" >&2; exit 1; }

# With ~/.config/paperboat-dev/winpool-gh.repo (owner/name; optional .token) machines start in that runner repository, on
# that owner's own job limit, so they leave the main repository's slots to CI and releases. Without it: this repository.
win_gh() {
  local conf=$HOME/.config/paperboat-dev/winpool-gh
  # a dispatch names its branch: without --ref gh asks GraphQL for the default branch (POOL_DEFAULT_BRANCH overrides, REST otherwise)
  if [ "$1 ${2:-}" = 'workflow run' ]; then set -- "$@" --ref "${POOL_DEFAULT_BRANCH:-$(win_gh api 'repos/{owner}/{repo}' --jq .default_branch)}"; fi
  [ -s "$conf.repo" ] || { gh "$@"; return; }
  if [ -s "$conf.token" ]; then GH_REPO=$(cat "$conf.repo") GH_TOKEN=$(cat "$conf.token") gh "$@"; else GH_REPO=$(cat "$conf.repo") gh "$@"; fi
}

# Writes the winpool-N hosts and makes ~/.ssh/config include them: the checks pass only a host name to ssh.
configure() {
  [ -f "$HOME/.ssh/winpool_controller" ] || die "missing ~/.ssh/winpool_controller (its public half is the repository variable WINPOOL_CONTROLLER_PUBKEY)"
  {
    # Every runner is a new machine with a new host key: kept in its own file, forgotten at each start.
    printf 'Host winpool-*\n  HostName 127.0.0.1\n  User runneradmin\n  ProxyJump %s\n  IdentityFile ~/.ssh/winpool_controller\n' "$JUMP"
    printf '  IdentitiesOnly yes\n  UserKnownHostsFile %s\n  StrictHostKeyChecking accept-new\n' "$KNOWN"
    for n in "${SLOTS[@]}"; do printf 'Host winpool-%d\n  Port %d\n' "$n" $((22200 + n)); done
  } > "$CONF"
  touch "$HOME/.ssh/config" && chmod 600 "$HOME/.ssh/config" "$CONF"
  grep -qxF 'Include winpool.conf' "$HOME/.ssh/config" || sed -i '1i Include winpool.conf' "$HOME/.ssh/config"
}

up() { # machine numbers whose tunnel port listens on the jump host
  local listening
  listening=$(timeout 30 ssh -o BatchMode=yes -o ConnectTimeout=15 "$JUMP" 'ss -ltnH') || die "cannot reach the jump host $JUMP"
  grep -oE '127\.0\.0\.1:222(0[1-9]|[12][0-9]|30) ' <<<"$listening" | sed -E 's/.*:222([0-9]{2}) /\1/; s/^0//' | sort -n || true
}

# keep's slot ranges: 1-5 in the runner repository win_gh names, 6-12 in this repository (own). 13-14 are left for
# Blacksmith runners on demand. start still sends any free slot to win_gh's.
pool_ranges() { echo "- 1-5 asc"; echo "own 6-12 asc"; }
pool_range_gh() { # KEY ARGS...
  local key=$1
  shift
  case $key in
    bs) pool_bs_gh "$BLACKSMITH_LABEL" "$@" ;;
    own) (cd "$HERE" && gh "$@") ;; # gh takes "this repository" from the working directory
    *) win_gh "$@" ;;
  esac
}

answers() { timeout 30 ssh -o BatchMode=yes -o ConnectTimeout=15 "winpool-$1" 'cmd /c exit 0' 2>/dev/null </dev/null; }

slot() { [[ ${1:-} =~ ^$SLOT_RE$ ]] || die "machine number must be 1-$MAX"; }

start() {
  local count=${1:-} hours=${2:-2} busy free=() n deadline
  [[ $count =~ ^([1-9]|1[0-4])$ ]] || die "usage: winpool.sh start N [HOURS] (N 1-14)" # 15-30 are Blacksmith's
  [[ $hours =~ ^[1-5]$ ]] || die "HOURS must be 1-5"
  # One start at a time on this controller, and a machine that was just started is taken before its tunnel is up:
  # two worktrees starting seconds apart otherwise pick the same numbers.
  mkdir -p "$CLAIMS"
  exec 9>"$CLAIMS/lock"
  echo "winpool: waiting for the start lock…" >&2
  flock -w 60 9 || die "start lock held by another start for >60s"
  busy=$(up; find "$CLAIMS" -regextype posix-extended -regex ".*/$SLOT_RE" -mmin -15 -printf '%f\n')
  for n in "${SLOTS[@]:0:14}"; do grep -qx "$n" <<<"$busy" || free+=("$n"); done
  [ "${#free[@]}" -ge "$count" ] || die "only ${#free[@]} of 14 machines are free (winpool.sh list)"
  free=("${free[@]:0:count}")
  for n in "${free[@]}"; do ssh-keygen -q -R "[127.0.0.1]:$((22200 + n))" -f "$KNOWN" >/dev/null 2>&1 || true; done
  echo "winpool: dispatching the GitHub workflow for slots ${free[*]} (holding the start lock)…" >&2
  # bounded: a hung GitHub call must not hold the start lock forever
  timeout 60 bash -c "$(declare -f win_gh); win_gh \"\$@\"" _ workflow run winpool.yml -f slots="$(IFS=,; echo "${free[*]}")" -f hours="$hours" >/dev/null || die "GitHub did not take the workflow dispatch within 60 s (or it failed): gh run list --workflow winpool.yml"
  for n in "${free[@]}"; do echo "$OWNER" > "$CLAIMS/$n"; pool_lease_note "$n" "$hours"; done
  flock -u 9
  pool_revoke "${free[@]}" || echo "winpool: could not revoke the previous machine records of ${free[*]}; sweep retries" >&2 # leftovers of the runner that held these slots
  echo "started machines ${free[*]} for ${hours} h; waiting for SSH (about 2 minutes)" >&2
  echo "winpool: waiting for SSH on slots ${free[*]}…" >&2
  deadline=$((SECONDS + 900))
  for n in "${free[@]}"; do
    until answers "$n"; do
      [ $SECONDS -lt $deadline ] || die "winpool-$n did not answer within 15 minutes: gh run list --workflow winpool.yml"
      sleep 10
    done
    echo "winpool-$n"
  done
}

owner() { cat "$CLAIMS/$1" 2>/dev/null || true; }

stop() { # only machines this caller started: another worktree's checks are running on the others
  # Machines stay up for the next lane; POOL_END=1 really ends one.
  if [ "${POOL_END:-}" != 1 ]; then release "$@"; return; fi
  local n rc=0 targets=("$@")
  [ $# -gt 0 ] || for n in $(up); do [ "$(owner "$n")" != "$OWNER" ] || targets+=("$n"); done
  for n in "${targets[@]}"; do
    slot "$n"
    [ "$(owner "$n")" = "$OWNER" ] || die "winpool-$n was not started by you ($OWNER) but by: $(owner "$n")"
    pool_revoke "$n" || rc=1 # the records go first: they stay online until the heartbeat times out after the runner ends
    ssh -o BatchMode=yes -o ConnectTimeout=15 "winpool-$n" 'cmd /c "echo stop>C:\winpool-stop"' </dev/null ||
      die "winpool-$n did not answer; it ends by itself after its hours"
    rm -f "$CLAIMS/$n"
    echo "winpool-$n stopping"
  done
  return $rc
}

release() { # the next worktree takes it: reuse takes seconds, a new runner minutes plus GitHub's queue
  local n rc=0
  [ $# -gt 0 ] || die "name the machine numbers to release"
  for n in "$@"; do
    slot "$n"
    [ "$(owner "$n")" = "$OWNER" ] || die "winpool-$n was not started by you ($OWNER) but by: $(owner "$n")"
    pool_revoke "$n" || rc=1
    rm -f "$CLAIMS/$n"; echo "winpool-$n released"
  done
  return $rc
}

record() { # a machine id paired on a runner you hold
  local n=${1:-}
  slot "$n"
  [ "$(owner "$n")" = "$OWNER" ] || die "winpool-$n was not started by you ($OWNER) but by: $(owner "$n")"
  pool_record "$n" "${2:-}"
}

sweep() { # runners that are not up (lease over) leave their machine records online until the heartbeat times out
  local ups busy dead=() n
  mkdir -p "$CLAIMS"
  # A caller may run this with errexit off (keep does): without the jump host's answer every slot would look dead.
  ups=$(up) || return 1
  busy=$(echo "$ups"; find "$CLAIMS" -regextype posix-extended -regex ".*/$SLOT_RE" -mmin -15 -printf '%f\n') # a runner still starting is not dead
  for n in "${SLOTS[@]}"; do grep -qx "$n" <<<"$busy" || dead+=("$n"); done
  pool_revoke "${dead[@]}"
}

command=${1:-}
[ $# -gt 0 ] && shift
case "$command" in
  start) configure; start "$@" ;;
  list) configure; for n in $(up); do echo "winpool-$n  $(owner "$n")"; done ;;
  ssh) configure; slot "${1:-}"; n=$1; shift; exec ssh "winpool-$n" "$@" ;;
  stop) configure; stop "$@" ;;
  release) configure; release "$@" ;;
  record) configure; record "$@" ;;
  sweep) configure; sweep ;;
  ondemand) configure; ondemand "$@" ;;
  destroy) configure; destroy "$@" ;;
  keep) configure; pool_keep "$@" ;;
  *) sed -n '2,17p' "$0" | sed 's/^# \{0,1\}//'; exit 2 ;;
esac
