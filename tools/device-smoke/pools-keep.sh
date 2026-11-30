#!/usr/bin/env bash
# Keeps `<pool>.sh keep` alive while work needs it: it runs as the transient user unit pb-keep-<pool>, outside the shell
# or agent that started it. systemd restarts it when it dies and forgets it once keep ends cleanly (`keep stop`, or idle).
# No unit file and no timer; after a reboot it is gone until work starts it again.
#
#   pools-keep.sh start POOL N [HOURS]   POOL = linuxpool|macpool|winpool; while it runs: only changes the target
#   pools-keep.sh stop POOL              ends keep (the runners stay up and expire on their own)
#   pools-keep.sh status                 each pool's unit, keep pid and last log lines
#
# Start it from a checkout that stays: the unit runs the scripts of the checkout it was started from.
set -euo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
LOG=${POOL_KEEP_LOG:-$HOME/.local/state/paperboat-dev/pool-keep.log}

die() { echo "pools-keep: $*" >&2; exit 1; }
say() { mkdir -p "$(dirname "$LOG")"; echo "$(date -u +%FT%TZ) $*" >> "$LOG"; }
pool_name() { [[ ${1:-} =~ ^(linuxpool|macpool|winpool)$ ]] || die "POOL is linuxpool, macpool or winpool"; }
claims() { echo "$HOME/.ssh/$1-claims"; }
unit_state() { systemctl --user show -p ActiveState --value "pb-keep-$1.service" 2>/dev/null || true; }
locked() { [ -e "$(claims "$1")/keep.lock" ] && ! flock -n "$(claims "$1")/keep.lock" true; }

start() {
  local pool=${1:-} count=${2:-} hours=${3:-5} var env=()
  pool_name "$pool"
  [[ $count =~ ^[1-9][0-9]?$ && $hours =~ ^[1-5]$ ]] || die "usage: pools-keep.sh start POOL N [HOURS 1-5]"
  case $(unit_state "$pool") in
    active | activating | reloading) # the unit's keep takes the new target; one waiting to be restarted reads it then
      if locked "$pool"; then exec "$HERE/$pool.sh" keep "$count" "$hours"; fi
      echo "$count $hours" > "$(claims "$pool")/keep.target"
      echo "pools-keep: pb-keep-$pool is restarting; its target is now $count ($hours h)"
      return 0 ;;
  esac
  ! locked "$pool" || die "an unsupervised $pool keep runs as pid $(cat "$(claims "$pool")/keep.pid" 2>/dev/null || echo unknown): stop it first ($pool.sh keep stop; runners stay up)"
  mkdir -p "$(claims "$pool")"
  echo "$count $hours" > "$(claims "$pool")/keep.target"
  # The user manager's environment is not this shell's. Only these names are passed on: never a token.
  for var in PATH HOME PB_RUNNER WINPOOL_JUMP ${!POOL_KEEP_@}; do
    [ -z "${!var:-}" ] || env+=("--setenv=$var=${!var}")
  done
  systemctl --user reset-failed "pb-keep-$pool.service" >/dev/null 2>&1 || true
  systemd-run --user --unit="pb-keep-$pool" --collect --quiet "${env[@]}" \
    --property=Restart=on-failure --property=RestartSec=30 \
    --property=StartLimitIntervalSec=900 --property=StartLimitBurst=10 \
    --property=KillMode=mixed --property=TimeoutStopSec=600 \
    --property="ExecStopPost=/usr/bin/env bash $HERE/pools-keep.sh exited $pool" \
    /usr/bin/env bash "$HERE/pools-keep.sh" run "$pool"
  say "$pool supervisor: started pb-keep-$pool: target=$count hours=$hours script=$HERE"
  echo "pools-keep: pb-keep-$pool started (journalctl --user -u pb-keep-$pool; log $LOG)"
}

# The unit's command. The target comes from keep.target, so a restart keeps a later `keep N`.
run() {
  local pool=${1:-} count hours
  pool_name "$pool"
  read -r count hours < "$(claims "$pool")/keep.target" || die "no target in $(claims "$pool")/keep.target"
  POOL_KEEP_SUPERVISED=yes exec bash "$HERE/$pool.sh" keep "$count" "$hours"
}

# ExecStopPost: why the unit's keep ended, as systemd saw it (covers SIGKILL and out of memory, which keep cannot log).
exited() {
  local next=''
  [ "${SERVICE_RESULT:-}" = success ] || next=': systemd restarts it in 30 s unless it was stopped or keeps failing'
  say "${1:-?} supervisor: keep ended: result=${SERVICE_RESULT:-?} code=${EXIT_CODE:-?} status=${EXIT_STATUS:-?}$next"
}

stop() {
  local pool=${1:-}
  pool_name "$pool"
  "$HERE/$pool.sh" keep stop
  systemctl --user stop "pb-keep-$pool.service" >/dev/null 2>&1 || true # one waiting to be restarted
}

status() {
  local pool
  for pool in linuxpool macpool winpool; do
    printf '%s unit=%s keep=%s\n' "$pool" "$(unit_state "$pool")" \
      "$(if locked "$pool"; then echo "pid $(cat "$(claims "$pool")/keep.pid" 2>/dev/null || echo unknown)"; else echo none; fi)"
  done
  [ ! -f "$LOG" ] || tail -n 8 "$LOG"
}

command=${1:-}
[ $# -gt 0 ] && shift
case "$command" in
  start | run | exited | stop | status) "$command" "$@" ;;
  *) sed -n '2,10p' "$0" | sed 's/^# \{0,1\}//'; exit 2 ;;
esac
