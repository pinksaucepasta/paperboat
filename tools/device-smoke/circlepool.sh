#!/usr/bin/env bash
# Temporary Linux test hosts on CircleCI's free open-source plan (.circleci/config.yml, pipeline definition e2e-pool), see README.md.
# Same design as linuxpool.sh (and the same controller key and jump host), on its own tunnel key and ports 22501-22530.
#
#   circlepool.sh start N [HOURS]   start N machines (HOURS is 1: CircleCI's free plan ends a job after 60 minutes), wait until SSH answers, print their targets
#                                   (CIRCLEPOOL_SSH_WAIT seconds, default QUEUE_WAIT; 0: return once dispatched)
#   circlepool.sh list              machines whose tunnel is up, and who started them
#   circlepool.sh ssh N [COMMAND]   SSH into machine N
#   circlepool.sh release N...      give up your claim but leave the machine running for the next worktree (stop does the same;
#                                   POOL_END=1 stop really ends one, and cancels the CircleCI run of one still queued)
#   circlepool.sh adopt [N]         claim a running machine nobody claims (default: the first one), print its target
#   circlepool.sh keep N [HOURS]    foreground loop: keep N machines up with more than 30 minutes of lease left (one per slot, started
#                                   as `start` does); run it as a systemd user unit, ctrl-c ends only the loop
#   circlepool.sh sweep             revoke the machine records of machines that are no longer up
#   circlepool.sh check             ask the live jump host whether every machine's port is allowed both ways (start asks it too)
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
CLAIMS=$HOME/.ssh/circlepool-claims # N: who started machine N; N.lease: "<epoch> <hours>" of its dispatch; N.run: its CircleCI run
CIRCLE_DIR=${CIRCLEPOOL_CONFIG_DIR:-$HOME/.config/paperboat-dev}
OWNER=${CIRCLEPOOL_OWNER:-$(git -C "$(dirname "$0")" rev-parse --show-toplevel)}
LEAD=${CIRCLEPOOL_KEEP_LEAD:-1800}     # keep: seconds of lease a machine needs left to count (hosts live 60 min)
INTERVAL=${CIRCLEPOOL_KEEP_INTERVAL:-120}
# A job waits in CircleCI's queue while lane CI holds the plan's 30 concurrent jobs: 17 minutes median, 36 at most on
# 2026-12-17. Its slot stays taken that long after the dispatch, so a queued job is never dispatched a second time.
QUEUE_WAIT=2700
SSH_WAIT=${CIRCLEPOOL_SSH_WAIT:-$QUEUE_WAIT}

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

# port_ok N: the live jump host lets the runners' tunnel account listen on machine N's port (sshd PermitListen and the
# tunnel key's permitlisten) and lets the controller open it (its key's permitopen). On 2026-12-17 it allowed 20 of the
# 30 ports and ten CircleCI jobs ran without ever being reachable. The fix is pool_jump_host.sh render, never a hand edit.
PROBE=5 # ssh's connect timeout; the listener is allowed when it still stands twice that long after the start
port_ok() {
  local port=$((PORT_BASE + $1)) key=$CIRCLE_DIR/circlepool_tunnel out rc=0
  [ -s "$key" ] || { echo "circlepool: missing $key (the runners' tunnel key)" >&2; return 1; }
  out=$(timeout $((PROBE * 2)) ssh -o BatchMode=yes -o ConnectTimeout="$PROBE" -o ExitOnForwardFailure=yes -o IdentitiesOnly=yes \
    -i "$key" -l winpool -N -R "127.0.0.1:$port:127.0.0.1:9" "$JUMP" 2>&1 </dev/null) || rc=$?
  if grep -q 'remote port forwarding failed' <<<"$out"; then
    echo "circlepool: the jump host refuses (or has in use) the runners' listener on port $port" >&2
    return 1
  elif [ "$rc" != 124 ]; then
    echo "circlepool: could not ask the jump host about port $port: exit $rc: ${out//$'\n'/ }" >&2
    return 1
  fi
  out=$(timeout 20 ssh -o BatchMode=yes -o ConnectTimeout=10 -W "127.0.0.1:$port" "$JUMP" 2>&1 </dev/null) || true
  if grep -q 'administratively prohibited' <<<"$out"; then
    echo "circlepool: the jump host refuses the controller's connections to port $port (permitopen)" >&2
    return 1
  fi
}

ports_ok() { # N...: port_ok for each, five at a time (sshd's MaxStartups drops more); a port that passed within a day is not asked again
  local n p rc=0 pids=()
  for n in "$@"; do
    [ -z "$(find "$CLAIMS" -maxdepth 1 -name "port-ok-$n" -mmin -1440 2>/dev/null)" ] || continue
    (port_ok "$n" && touch "$CLAIMS/port-ok-$n") & pids+=($!)
    if [ "${#pids[@]}" -ge 5 ]; then for p in "${pids[@]}"; do wait "$p" || rc=1; done; pids=(); fi
  done
  for p in ${pids[@]+"${pids[@]}"}; do wait "$p" || rc=1; done
  [ "$rc" = 0 ] || echo "circlepool: render the jump host's files with pool_jump_host.sh and install them (its header says how)" >&2
  return $rc
}

check() { # every machine that is not up: its port, asked anew
  local n busy free=()
  mkdir -p "$CLAIMS"
  busy=$(up)
  for n in $(seq "$MAX"); do grep -qx "$n" <<<"$busy" || { free+=("$n"); rm -f "$CLAIMS/port-ok-$n"; }; done
  ports_ok ${free[@]+"${free[@]}"} && echo "circlepool: ${#free[@]} free port(s) allowed both ways; $(grep -c . <<<"$busy" || true) machine(s) up"
}

# dispatch SLOT HOURS: one pipeline run on CircleCI, its run id kept (N.run) so that one still queued can be cancelled.
# The token goes to the CLI in its environment, never on a command line. Exit 1 when the trigger failed.
dispatch() {
  local project definition branch=${CIRCLEPOOL_BRANCH:-circlepool-pool} out
  [ -s "$CIRCLE_DIR/circlepool.project" ] && [ -s "$CIRCLE_DIR/circlepool.definition" ] && [ -s "$HOME/.config/circleci/token" ] ||
    die "missing $CIRCLE_DIR/circlepool.project, circlepool.definition or ~/.config/circleci/token"
  project=$(head -n1 "$CIRCLE_DIR/circlepool.project"); definition=$(head -n1 "$CIRCLE_DIR/circlepool.definition")
  out=$(CIRCLE_TOKEN=$(cat "$HOME/.config/circleci/token") circleci run trigger -b "$branch" --project "$project" \
    --definition-id "$definition" --param slot="$1" --param hours="$2" 2>&1) || return 1
  grep -oE '[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}' <<<"$out" | tail -n 1 > "$CLAIMS/$1.run" || true
  echo "$(date +%s) $2" > "$CLAIMS/$1.lease"
}

cancel() { # N: cancel the CircleCI run of machine N (one still queued answers no ssh); exit 1 when there is none to cancel
  local run project
  run=$(cat "$CLAIMS/$1.run" 2>/dev/null || true); project=$(head -n1 "$CIRCLE_DIR/circlepool.project" 2>/dev/null || true)
  [ -n "$run" ] && [ -n "$project" ] || return 1
  CIRCLE_TOKEN=$(cat "$HOME/.config/circleci/token") circleci run cancel "$run" --force --project "$project" >/dev/null 2>&1
}

start() {
  local count=${1:-} hours=${2:-1} busy free=() n deadline started=()
  [[ $count =~ ^$SLOT_RE$ ]] || die "usage: circlepool.sh start N [HOURS] (N 1-$MAX)"
  [[ $hours =~ ^1$ ]] || die "HOURS must be 1: the free plan ends a job after 60 minutes"
  [[ $SSH_WAIT =~ ^[0-9]+$ ]] || die "CIRCLEPOOL_SSH_WAIT must be seconds"
  # One start at a time on this controller, and a machine that was just started is taken before its tunnel is up.
  mkdir -p "$CLAIMS"
  exec 9>"$CLAIMS/lock"; flock 9
  busy=$(up; find "$CLAIMS" -regextype posix-extended -regex ".*/$SLOT_RE" -mmin -$((QUEUE_WAIT / 60)) -printf '%f\n')
  for n in $(seq "$MAX"); do grep -qx "$n" <<<"$busy" || free+=("$n"); done
  [ "${#free[@]}" -ge "$count" ] || die "only ${#free[@]} of $MAX machines are free (circlepool.sh list)"
  free=("${free[@]:0:count}")
  ports_ok "${free[@]}" || die "not starting machines the jump host would leave unreachable"
  for n in "${free[@]}"; do ssh-keygen -q -R "[127.0.0.1]:$((PORT_BASE + n))" -f "$KNOWN" >/dev/null 2>&1 || true; done
  for n in "${free[@]}"; do
    if ! dispatch "$n" "$hours"; then # the ones already dispatched are announced, so that whoever asked can end them
      [ "${#started[@]}" = 0 ] || echo "started machines ${started[*]} for ${hours} h" >&2
      die "could not trigger the pipeline for slot $n"
    fi
    echo "$OWNER" > "$CLAIMS/$n"; started+=("$n")
  done
  flock -u 9
  pool_revoke "${free[@]}" || echo "circlepool: could not revoke the previous machine records of ${free[*]}; sweep retries" >&2
  echo "started machines ${free[*]} for ${hours} h; waiting for SSH (about 2 minutes, longer while CircleCI queues the job)" >&2
  [ "$SSH_WAIT" -gt 0 ] || return 0
  deadline=$((SECONDS + SSH_WAIT))
  for n in "${free[@]}"; do
    until answers "$n"; do
      [ $SECONDS -lt $deadline ] || die "circlepool-$n did not answer within $SSH_WAIT s: circleci run list"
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
    if ssh -o BatchMode=yes -o ConnectTimeout=15 "circlepool-$n" 'touch /tmp/circlepool-stop' </dev/null; then
      echo "circlepool-$n stopping"
    elif cancel "$n"; then
      echo "circlepool-$n cancelled (its CircleCI run did not answer ssh: still queued or gone)"
    else
      die "circlepool-$n did not answer and its CircleCI run could not be cancelled; it ends by itself after its hours"
    fi
    rm -f "${CLAIMS:?}/${n:?}"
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
  busy=$(up; find "$CLAIMS" -regextype posix-extended -regex ".*/$SLOT_RE" -mmin -$((QUEUE_WAIT / 60)) -printf '%f\n') # a machine still starting or queued is not dead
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
    # on their way: dispatched within QUEUE_WAIT and not up yet
    coming=0
    for n in $(find "$CLAIMS" -regextype posix-extended -regex ".*/$SLOT_RE" -mmin -$((QUEUE_WAIT / 60)) -printf '%f\n'); do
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
  check) configure; check ;;
  start) configure; start "$@" ;;
  list) configure; for n in $(up); do echo "circlepool-$n  $(owner "$n")"; done ;;
  ssh) configure; slot "${1:-}"; n=$1; shift; exec ssh "circlepool-$n" "$@" ;;
  stop) configure; stop "$@" ;;
  release) configure; release "$@" ;;
  adopt) configure; adopt "$@" ;;
  keep) configure; keep "$@" ;;
  sweep) configure; sweep ;;
  *) sed -n '2,16p' "$0" | sed 's/^# \{0,1\}//'; exit 2 ;;
esac
