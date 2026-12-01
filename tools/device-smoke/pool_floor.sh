#!/usr/bin/env bash
# Free floor: keeps FLOOR_LINUX / FLOOR_WINDOWS hosts FREE on the runner board until a stop time, topping up what the
# lease-less (Azure and static) and GitHub pool hosts do not cover with paid Blacksmith runners.
#   pool_floor.sh run HH:MM-or-epoch    until then (at most 10 h ahead: paid hosts never stay by accident)
#   pool_floor.sh once                  one round, then wait for its launches (tests)
# A host counts as free only with FLOOR_LEAD (30 min) of lease left, so its replacement starts 30 min ahead.
# A floor runner is an ordinary pool host: `runner take linuxpool` hands it out and `runner free` keeps it. The held
# ones and the free ones the floor still needs are logged in to every round; the others, and all of them after this
# ends, destroy themselves after 20 min without an SSH session. macOS is only reported (FLOOR_MACOS): it comes from the macpool keep.
# It also warns, once each, about a held host with under 30 min of lease left. A lease cannot be extended: move the job.
set -uo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
RUNNER=${PB_RUNNER:-$HOME/bin/runner}
STATE=${POOL_FLOOR_STATE:-$HOME/.local/state/paperboat-dev/floor}
LOG=${POOL_FLOOR_LOG:-$HOME/.local/state/paperboat-dev/pool-floor.log}
FLOOR_LINUX=${FLOOR_LINUX:-15} FLOOR_WINDOWS=${FLOOR_WINDOWS:-2} FLOOR_MACOS=${FLOOR_MACOS:-1}
FLOOR_LEAD=${FLOOR_LEAD:-30} FLOOR_INTERVAL=${FLOOR_INTERVAL:-60} FLOOR_HOURS=${FLOOR_HOURS:-3}
FLOOR_BACKOFF=${FLOOR_BACKOFF:-300}
LEASELESS='az-[a-z0-9-]+|pbvm2|pbvm3|hermes'

die() { echo "pool-floor: $*" >&2; exit 1; }
say() {
  mkdir -p "$(dirname "$LOG")"
  [ "$(stat -c %s "$LOG" 2>/dev/null || echo 0)" -lt 1000000 ] || mv -f "$LOG" "$LOG.1"
  echo "$(date -u +%FT%TZ) $*" >> "$LOG"
}
claims() { echo "$HOME/.ssh/$1-claims"; }
floor_marked() { # NAME: a floor runner whose lease has not ended
  local end=''
  [[ $1 =~ ^(linuxpool|winpool)-([0-9]+)$ ]] || return 1
  local f; f=$(claims "${BASH_REMATCH[1]}")/${BASH_REMATCH[2]}.floor
  [ -s "$f" ] && read -r end < "$f" && [[ $end =~ ^[0-9]+$ ]] && [ "$end" -gt "$(date +%s)" ]
}

# free_hosts BOARD POOL: "MINUTES NAME" of each free pool host with enough lease left.
free_hosts() {
  awk -v p="^$2-[0-9]+$" -v lead="$FLOOR_LEAD" '$1 ~ p && $2 == "up" && $3 == "FREE" && match($0, /\([0-9]+m left\)/) {
    m = substr($0, RSTART + 1, RLENGTH - 8) + 0; if (m >= lead) print m, $1 }' <<<"$1"
}
leaseless_free() { grep -cE "^($LEASELESS) +up +FREE" <<<"$1" || true; }

login() { (timeout 20 ssh -o BatchMode=yes -o ConnectTimeout=8 -- "$1" "exit 0" </dev/null >/dev/null 2>&1 &) 8>&-; }

launch() { # POOL: one Blacksmith runner, turned into a floor runner once it answers
  local pool=$1 out name n dir
  if ! out=$(bash "$HERE/$pool.sh" ondemand "$FLOOR_HOURS" 2>&1); then
    say "$pool: Blacksmith start FAILED: $(tr '\n' ' ' <<<"$out" | tail -c 300)"
    echo $(($(date +%s) + FLOOR_BACKOFF)) > "$STATE/$pool.backoff"
    return 1
  fi
  name=${out##*$'\n'} n=${out##*-} dir=$(claims "$pool")
  [[ $name =~ ^$pool-[0-9]+$ ]] || { say "$pool: ondemand named no runner"; return 1; }
  echo $(($(date +%s) + FLOOR_HOURS * 3600)) > "$dir/$n.floor" # before the on-demand mark goes: never neither
  : > "$dir/$n.ondemand"                                       # `runner take` may hand it out; `free` keeps it
  : > "$dir/$n"
  touch -d '1 hour ago' "$dir/$n"
  say "$name is a free floor runner (lease $FLOOR_HOURS h)"
}

pending() { # POOL: launches still on their way
  local f count=0
  for f in "$STATE/$1".launch.*; do
    [ -e "$f" ] || continue
    if kill -0 "${f##*.}" 2>/dev/null; then count=$((count + 1)); else : > "$f"; mv -f "$f" "$STATE/done.$1"; fi
  done
  echo "$count"
}

start_launches() { # POOL N
  local i until_=0
  [ ! -s "$STATE/$1.backoff" ] || read -r until_ < "$STATE/$1.backoff" || true
  [ "$(date +%s)" -ge "$until_" ] || return 0
  for ((i = 0; i < $2; i++)); do
    ( launch "$1" ) </dev/null >/dev/null 2>&1 8>&- &
    : > "$STATE/$1.launch.$!"
  done
  say "$1: starting $2 Blacksmith runner(s)"
}

round() {
  local board pool floor base paid hosts name mins coming deficit need summary=''
  local -A on_way=()
  # Counted before the board is read: a launch ending in between is then counted twice, never missed and doubled.
  on_way[linuxpool]=$(pending linuxpool) on_way[winpool]=$(pending winpool)
  board=$("$RUNNER" board 2>/dev/null) || { say "cannot read the runner board: nothing done"; return 1; }
  for pool in linuxpool winpool; do
    if [ "$pool" = linuxpool ]; then floor=$FLOOR_LINUX base=$(leaseless_free "$board")
    else floor=$FLOOR_WINDOWS base=0; fi
    paid=()
    hosts=$(free_hosts "$board" "$pool" | sort -rn)
    while read -r mins name; do
      [ -n "$name" ] || continue
      if floor_marked "$name"; then paid+=("$name"); else base=$((base + 1)); fi
    done <<<"$hosts"
    # Log in only to as many free floor runners as the floor still needs, longest lease first.
    need=$((floor - base))
    for name in ${paid[@]+"${paid[@]}"}; do
      [ "$need" -gt 0 ] || break
      login "$name"
      need=$((need - 1))
    done
    coming=${on_way[$pool]}
    deficit=$((floor - base - ${#paid[@]} - coming))
    [ "$deficit" -le 0 ] || start_launches "$pool" "$deficit"
    summary+="$pool free=$((base + ${#paid[@]}))/$floor (paid ${#paid[@]}) coming=$coming new=$((deficit > 0 ? deficit : 0)); "
  done
  # A held floor runner is wanted too: a lane that has not logged in yet must not lose it.
  for name in $(awk '$3 == "held" { print $1 }' <<<"$board"); do
    if floor_marked "$name"; then login "$name"; fi
  done
  summary+="macpool free=$(free_hosts "$board" macpool | grep -c . || true)/$FLOOR_MACOS"
  say "status $summary"
  warn_held "$board"
}

warn_held() { # BOARD: one warning per held host and holder once under 30 min of lease are left
  local line name mins key
  while IFS= read -r line; do
    [[ $line =~ ^((linuxpool|macpool|winpool)-[0-9]+)\ up\ held\ .*\(([0-9]+)m\ left\) ]] || continue
    name=${BASH_REMATCH[1]} mins=${BASH_REMATCH[3]}
    [ "$mins" -lt 30 ] || continue
    key=$(sed -E 's/ held [0-9]+m / held /; s/\|.*//' <<<"$line" | md5sum | cut -c1-16)
    [ ! -e "$STATE/warned.$key" ] || continue
    : > "$STATE/warned.$key"
    say "WARNING held host ends in $mins min, move its job (runner take --min M): ${line:0:200}"
  done <<<"$1"
}

run() {
  local stop=${1:-} now
  now=$(date +%s)
  [[ $stop =~ ^[0-9]{9,}$ ]] || stop=$(date -d "$stop" +%s 2>/dev/null) || die "usage: pool_floor.sh run HH:MM-or-epoch"
  [ "$stop" -gt "$now" ] || stop=$((stop + 86400))
  [ $((stop - now)) -le 36000 ] || die "the stop time is more than 10 h ahead"
  mkdir -p "$STATE"
  exec 8>>"$STATE/lock"
  flock -n 8 || die "a floor already runs"
  say "floor started until $(date -d "@$stop" +%H:%M): linux=$FLOOR_LINUX windows=$FLOOR_WINDOWS macos=$FLOOR_MACOS"
  while [ "$(date +%s)" -lt "$stop" ]; do
    round || true
    sleep "$FLOOR_INTERVAL" 8>&-
  done
  say "floor ended at its stop time: free floor runners destroy themselves after 20 idle minutes"
}

case ${1:-} in
  run) shift; run "$@" ;;
  once) mkdir -p "$STATE"; round; wait ;;
  *) sed -n '2,12p' "$0" | sed 's/^# \{0,1\}//'; exit 2 ;;
esac
