#!/usr/bin/env bash
# Temporary Linux test hosts on CircleCI's free open-source plan (.circleci/config.yml, pipeline definition e2e-pool), see README.md.
# Same design as linuxpool.sh (and the same controller key and jump host), on its own tunnel key and ports 22501-22530.
#
#   circlepool.sh start N [HOURS]   start N machines (HOURS is 1: CircleCI's free plan ends a job after 60 minutes), wait until SSH answers, print their targets
#   circlepool.sh list              machines whose tunnel is up, and who started them
#   circlepool.sh ssh N [COMMAND]   SSH into machine N
#   circlepool.sh release N...      give up your claim but leave the machine running for the next worktree (stop does the same;
#                                   POOL_END=1 stop really ends one)
#   circlepool.sh adopt [N]         claim a running machine nobody claims (default: the first one), print its target
#   circlepool.sh keep N [HOURS]    foreground loop: keep N machines up with more than 30 minutes of lease left (one per slot, started
#                                   as `start` does); run it as a systemd user unit, ctrl-c ends only the loop
#   circlepool.sh sweep             revoke the machine records of machines that are no longer up
#
# Machine N is the SSH host circlepool-N: user runner (passwordless sudo, docker), reached through the jump host's loopback port
# 22500+N with the key ~/.ssh/winpool_controller. A machine is one CircleCI job (`hours` is its lease; a job cannot be extended).
# The pipeline is triggered with the CircleCI token in ~/.config/circleci/token (never printed); the project slug and the
# pipeline definition id are the first lines of ~/.config/paperboat-dev/circlepool.project and circlepool.definition. The branch
# whose .circleci/config.yml runs is CIRCLEPOOL_BRANCH (default circlepool-pool: main's config.yml is the CI pipeline now).
set -euo pipefail

JUMP=${WINPOOL_JUMP:-$(python3 "$(dirname "$0")/dev_targets.py" pool_jump)}
[ -n "$JUMP" ] || { echo 'circlepool: configure pool_jump in the local development targets' >&2; exit 2; }
MAX=30
SLOT_RE='([1-9]|[12][0-9]|30)' # 1-MAX
PORT_BASE=22500
CONF=$HOME/.ssh/circlepool.conf
KNOWN=$HOME/.ssh/circlepool_known_hosts
CLAIMS=$HOME/.ssh/circlepool-claims # N: who started machine N; N.lease: "<epoch> <hours>" of its dispatch
CIRCLE_DIR=${CIRCLEPOOL_CONFIG_DIR:-$HOME/.config/paperboat-dev}
OWNER=${CIRCLEPOOL_OWNER:-$(git -C "$(dirname "$0")" rev-parse --show-toplevel)}
LEAD=${CIRCLEPOOL_KEEP_LEAD:-1800}     # keep: seconds of lease a machine needs left to count (hosts live 60 min)
INTERVAL=${CIRCLEPOOL_KEEP_INTERVAL:-120}

POOL=circlepool
. "$(dirname "$0")/pool_revoke.sh" # the end of a machine revokes its Paperboat machine records first

die() { echo "circlepool: $*" >&2; exit 1; }

# Writes the circlepool-N hosts and makes ~/.ssh/config include them: the checks pass only a host name to ssh.
configure() {
  [ -f "$HOME/.ssh/winpool_controller" ] || die "missing ~/.ssh/winpool_controller (its public half is the project variable CIRCLEPOOL_CONTROLLER_PUBKEY)"
  {
    # Every machine is new, with a new host key: kept in its own file, forgotten at each start.
    printf 'Host circlepool-*\n  HostName 127.0.0.1\n  User runner\n  ProxyJump %s\n  IdentityFile ~/.ssh/winpool_controller\n' "$JUMP"
    printf '  IdentitiesOnly yes\n  UserKnownHostsFile %s\n  StrictHostKeyChecking accept-new\n' "$KNOWN"
    for n in $(seq "$MAX"); do printf 'Host circlepool-%d\n  Port %d\n' "$n" $((PORT_BASE + n)); done
  } > "$CONF"
  touch "$HOME/.ssh/config" && chmod 600 "$HOME/.ssh/config" "$CONF"
  grep -qxF 'Include circlepool.conf' "$HOME/.ssh/config" || sed -i '1i Include circlepool.conf' "$HOME/.ssh/config"
}

up() { # machine numbers whose tunnel port listens on the jump host
  local listening
  listening=$(ssh -o BatchMode=yes -o ConnectTimeout=15 "$JUMP" 'ss -ltnH') || die "cannot reach the jump host $JUMP"
  grep -oE '127\.0\.0\.1:225(0[1-9]|[12][0-9]|30) ' <<<"$listening" | sed -E 's/.*:225([0-9]{2}) /\1/; s/^0//' | sort -n || true
}

answers() { ssh -o BatchMode=yes -o ConnectTimeout=15 "circlepool-$1" true 2>/dev/null </dev/null; }

slot() { [[ ${1:-} =~ ^$SLOT_RE$ ]] || die "machine number must be 1-$MAX"; }

# dispatch SLOT HOURS: one pipeline run on CircleCI. The token goes to the CLI in its environment, never on a command line.
dispatch() {
  local project definition branch=${CIRCLEPOOL_BRANCH:-circlepool-pool}
  [ -s "$CIRCLE_DIR/circlepool.project" ] && [ -s "$CIRCLE_DIR/circlepool.definition" ] && [ -s "$HOME/.config/circleci/token" ] ||
    die "missing $CIRCLE_DIR/circlepool.project, circlepool.definition or ~/.config/circleci/token"
  project=$(head -n1 "$CIRCLE_DIR/circlepool.project"); definition=$(head -n1 "$CIRCLE_DIR/circlepool.definition")
  CIRCLE_TOKEN=$(cat "$HOME/.config/circleci/token") circleci run trigger -b "$branch" --project "$project" \
    --definition-id "$definition" --param slot="$1" --param hours="$2" >/dev/null || die "could not trigger the pipeline for slot $1"
  echo "$(date +%s) $2" > "$CLAIMS/$1.lease"
}

start() {
  local count=${1:-} hours=${2:-1} busy free=() n deadline
  [[ $count =~ ^$SLOT_RE$ ]] || die "usage: circlepool.sh start N [HOURS] (N 1-$MAX)"
  [[ $hours =~ ^1$ ]] || die "HOURS must be 1: the free plan ends a job after 60 minutes"
  # One start at a time on this controller, and a machine that was just started is taken before its tunnel is up.
  mkdir -p "$CLAIMS"
  exec 9>"$CLAIMS/lock"; flock 9
  busy=$(up; find "$CLAIMS" -regextype posix-extended -regex ".*/$SLOT_RE" -mmin -15 -printf '%f\n')
  for n in $(seq "$MAX"); do grep -qx "$n" <<<"$busy" || free+=("$n"); done
  [ "${#free[@]}" -ge "$count" ] || die "only ${#free[@]} of $MAX machines are free (circlepool.sh list)"
  free=("${free[@]:0:count}")
  for n in "${free[@]}"; do ssh-keygen -q -R "[127.0.0.1]:$((PORT_BASE + n))" -f "$KNOWN" >/dev/null 2>&1 || true; done
  for n in "${free[@]}"; do dispatch "$n" "$hours"; echo "$OWNER" > "$CLAIMS/$n"; done
  flock -u 9
  pool_revoke "${free[@]}" || echo "circlepool: could not revoke the previous machine records of ${free[*]}; sweep retries" >&2
  echo "started machines ${free[*]} for ${hours} h; waiting for SSH (about 2 minutes)" >&2
  deadline=$((SECONDS + 900))
  for n in "${free[@]}"; do
    until answers "$n"; do
      [ $SECONDS -lt $deadline ] || die "circlepool-$n did not answer within 15 minutes: circleci run list"
      sleep 10
    done
    echo "circlepool-$n"
  done
}

owner() { cat "$CLAIMS/$1" 2>/dev/null || true; }

stop() { # machines stay up for the next lane; POOL_END=1 really ends one
  if [ "${POOL_END:-}" != 1 ]; then release "$@"; return; fi
  local n rc=0 targets=("$@")
  [ $# -gt 0 ] || for n in $(up); do [ "$(owner "$n")" != "$OWNER" ] || targets+=("$n"); done
  for n in "${targets[@]}"; do
    slot "$n"
    [ "$(owner "$n")" = "$OWNER" ] || die "circlepool-$n was not started by you ($OWNER) but by: $(owner "$n")"
    pool_revoke "$n" || rc=1 # the records go first: they stay online until the heartbeat times out after the job ends
    ssh -o BatchMode=yes -o ConnectTimeout=15 "circlepool-$n" 'touch /tmp/circlepool-stop' </dev/null ||
      die "circlepool-$n did not answer; it ends by itself after its hours"
    rm -f "${CLAIMS:?}/${n:?}"
    echo "circlepool-$n stopping"
  done
  return $rc
}

release() { # the next worktree adopts it: reuse takes seconds, a new machine minutes
  local n rc=0
  [ $# -gt 0 ] || die "name the machine numbers to release"
  for n in "$@"; do
    slot "$n"
    [ "$(owner "$n")" = "$OWNER" ] || die "circlepool-$n was not started by you ($OWNER) but by: $(owner "$n")"
    pool_revoke "$n" || rc=1
    rm -f "${CLAIMS:?}/${n:?}"; echo "circlepool-$n released"
  done
  return $rc
}

adopt() {
  local n
  mkdir -p "$CLAIMS"
  exec 9>"$CLAIMS/lock"; flock 9
  for n in ${1:-$(up)}; do
    slot "$n"
    [ -z "$(owner "$n")" ] && answers "$n" || continue
    echo "$OWNER" > "$CLAIMS/$n"; rm -f "${CLAIMS:?}/${n:?}.machines"; echo "circlepool-$n"; return
  done
  die "no running unclaimed machine (circlepool.sh list); use circlepool.sh start 1"
}

sweep() { # machines that are not up (lease over) leave their machine records online until the heartbeat times out
  local busy dead=() n
  mkdir -p "$CLAIMS"
  busy=$(up; find "$CLAIMS" -regextype posix-extended -regex ".*/$SLOT_RE" -mmin -15 -printf '%f\n') # a machine still starting is not dead
  for n in $(seq "$MAX"); do grep -qx "$n" <<<"$busy" || dead+=("$n"); done
  pool_revoke "${dead[@]}"
}

lease_left() { # SLOT: seconds of lease left from the dispatch note; 0 without one
  local at='' hours=''
  read -r at hours < "$CLAIMS/$1.lease" 2>/dev/null || true
  if [[ $at =~ ^[0-9]+$ && $hours =~ ^[1-5]$ ]]; then echo $((at + hours * 3600 - $(date +%s))); else echo 0; fi
}

keep() { # N [HOURS]: one round per INTERVAL until killed
  local want=${1:-} hours=${2:-1} have n coming running
  [[ $want =~ ^$SLOT_RE$ ]] || die "usage: circlepool.sh keep N [HOURS]"
  mkdir -p "$CLAIMS"
  while true; do
    have=0; running=$(up)
    for n in $running; do if [ "$(lease_left "$n")" -gt "$LEAD" ]; then have=$((have + 1)); fi; done
    # on their way: dispatched in the last 15 minutes and not up yet
    coming=0
    for n in $(find "$CLAIMS" -regextype posix-extended -regex ".*/$SLOT_RE" -mmin -15 -printf '%f\n'); do
      grep -qx "$n" <<<"$running" || coming=$((coming + 1))
    done
    if [ $((have + coming)) -lt "$want" ]; then
      echo "$(date -u +%FT%TZ) circlepool keep: $have up with lease, $coming on their way, want $want: starting $((want - have - coming))" >&2
      (OWNER=circlepool-keep; start $((want - have - coming)) "$hours" >/dev/null) || echo 'circlepool keep: start failed, next round retries' >&2
    fi
    sleep "$INTERVAL"
  done
}

command=${1:-}
[ $# -gt 0 ] && shift
case "$command" in
  start) configure; start "$@" ;;
  list) configure; for n in $(up); do echo "circlepool-$n  $(owner "$n")"; done ;;
  ssh) configure; slot "${1:-}"; n=$1; shift; exec ssh "circlepool-$n" "$@" ;;
  stop) configure; stop "$@" ;;
  release) configure; release "$@" ;;
  adopt) configure; adopt "$@" ;;
  keep) configure; keep "$@" ;;
  sweep) configure; sweep ;;
  *) sed -n '2,14p' "$0" | sed 's/^# \{0,1\}//'; exit 2 ;;
esac
