#!/usr/bin/env bash
# Temporary macOS test machines on GitHub-hosted runners (.github/workflows/macpool.yml), see README.md.
# Same design as winpool.sh (and the same controller key and tunnel secrets), on its own ports 22301-22315.
# GitHub runs 5 macOS jobs per repository owner at once, so the 15 slots are three owners' runner repositories:
#   1-5 linuxpool-gh (second account), 6-10 winpool-gh (third owner), 11-15 this checkout's repository (shares its 5 with CI)
# Blacksmith Macs are paid by the minute: neither start nor keep ever requests one. With linuxpool-gh switched off they
# are on demand in its slots 1-5, destroyed as soon as they are freed, and they end by themselves after 20 idle minutes.
#
#   macpool.sh ondemand [HOURS]  one Blacksmith Mac (lease HOURS 1-3, default 2), waits for SSH (`runner take --blacksmith`)
#   macpool.sh destroy N         cancel the Blacksmith run behind machine N; does nothing to any other (`runner free`)
#
#   macpool.sh start N [HOURS]   start N machines (HOURS 1-5, default 2), wait until SSH answers, print their targets
#   macpool.sh keep N [HOURS]    keep N runners up while work needs them (HOURS default 5): start it with pools-keep.sh
#   macpool.sh list              machines whose tunnel is up, and who started them
#   macpool.sh ssh N [COMMAND]   SSH into machine N
#   macpool.sh stop N...           hand machines back (they stay up for the next lane; POOL_END=1 really ends one)
#   macpool.sh release N...      give up your claim but leave the machine running for the next worktree
#   macpool.sh adopt [N]         claim a running machine nobody claims (default: the first one), print its target
#   macpool.sh record N ID       remember a machine id paired on machine N (optional: revokes also find machines by name)
#   macpool.sh sweep             revoke the machine records of machines that are no longer up (keep runs it at its start and exit)
#
# Machine N is the SSH host macpool-N: user runner (passwordless sudo), reached through the jump host's loopback port
# 22300+N with the key ~/.ssh/winpool_controller. "You" is your worktree (or MACPOOL_OWNER): every worktree starts its
# machines from this one controller, which is where the start lock and the owner records live.
set -euo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)

JUMP=${WINPOOL_JUMP:-$(python3 "$(dirname "$0")/dev_targets.py" pool_jump)}
[ -n "$JUMP" ] || { echo 'configure pool_jump in local development targets' >&2; exit 2; }
MAX=15
SLOT_RE='([1-9]|1[0-5])' # 1-MAX
CONF=$HOME/.ssh/macpool.conf
KNOWN=$HOME/.ssh/macpool_known_hosts
PORT_BASE=22300
CLAIMS=$HOME/.ssh/macpool-claims # N: who started machine N
OWNER=${MACPOOL_OWNER:-$(git -C "$(dirname "$0")" rev-parse --show-toplevel)}

POOL=macpool
. "$HERE/pool_revoke.sh" # the end of a runner revokes its Paperboat machine records first
. "$HERE/pool_keep.sh"

die() { echo "macpool: $*" >&2; exit 1; }

# Writes the macpool-N hosts and makes ~/.ssh/config include them: the checks pass only a host name to ssh.
configure() {
  [ -f "$HOME/.ssh/winpool_controller" ] || die "missing ~/.ssh/winpool_controller (its public half is the repository variable WINPOOL_CONTROLLER_PUBKEY)"
  {
    # Every runner is a new machine with a new host key: kept in its own file, forgotten at each start.
    printf 'Host macpool-*\n  HostName 127.0.0.1\n  User runner\n  ProxyJump %s\n  IdentityFile ~/.ssh/winpool_controller\n' "$JUMP"
    printf '  IdentitiesOnly yes\n  UserKnownHostsFile %s\n  StrictHostKeyChecking accept-new\n' "$KNOWN"
    for n in $(seq 8); do printf 'Host macpool-%d\n  Port %d\n' "$n" $((22300 + n)); done
  } > "$CONF"
  # 9-MAX in their own file: an older copy of this script rewrites macpool.conf with 1-8 only. Their other settings come
  # from the macpool-* block above.
  for n in $(seq 9 "$MAX"); do printf 'Host macpool-%d\n  Port %d\n' "$n" $((22300 + n)); done > "${CONF%.conf}-ext.conf"
  touch "$HOME/.ssh/config" && chmod 600 "$HOME/.ssh/config" "$CONF"
  grep -qxF 'Include macpool.conf' "$HOME/.ssh/config" || sed -i '1i Include macpool.conf' "$HOME/.ssh/config"
  chmod 600 "${CONF%.conf}-ext.conf"
  grep -qxF 'Include macpool-ext.conf' "$HOME/.ssh/config" || sed -i '1i Include macpool-ext.conf' "$HOME/.ssh/config"
}

up() { # machine numbers whose tunnel port listens on the jump host
  local listening
  listening=$(timeout 30 ssh -o BatchMode=yes -o ConnectTimeout=15 "$JUMP" 'ss -ltnH') || die "cannot reach the jump host $JUMP"
  grep -oE '127\.0\.0\.1:223(0[1-9]|1[0-5]) ' <<<"$listening" | sed -E 's/.*:223([0-9]{2}) /\1/; s/^0//' | sort -n || true
}

pending() { # machine numbers whose GitHub job is still queued or starting: GitHub's Mac queue can outlast any claim age
  local run status key
  for key in $(pool_ranges | cut -d' ' -f1) own; do # every runner repository, and this one, where older copies dispatch
    for status in queued in_progress; do
      for run in $(pool_range_gh "$key" run list --workflow macpool.yml --status "$status" --limit 20 --json databaseId --jq '.[].databaseId'); do
        pool_range_gh "$key" api "repos/{owner}/{repo}/actions/runs/$run/jobs" --jq '.jobs[] | select(.status != "completed") | .name' |
          sed -nE "s/^macpool-$SLOT_RE\$/\1/p"
      done
    done
  done
}

BLACKSMITH_LABEL=blacksmith-6vcpu-macos-26

# Slot ranges, 5 per GitHub owner (GitHub's macOS limit per owner). KEY "-": the second account's runner repository when this
# controller has one (else this repository); winpool-gh: the third owner, only with its .repo file; own: this repository.
pool_ranges() {
  pool_off linuxpool-gh || echo "- 1-5 asc"
  [ ! -s "$HOME/.config/paperboat-dev/winpool-gh.repo" ] || echo "winpool-gh 6-10 asc"
  echo "own 11-15 asc"
}
pool_range_gh() { # KEY ARGS...: gh against that range's runner repository
  local key=$1; shift
  case $key in
    bs) pool_bs_gh "$BLACKSMITH_LABEL" "$@" ;;
    own) (cd "$HERE" && gh "$@") ;; # gh takes "this repository" from the working directory
    -) POOL_GH='' pool_gh "$@" ;;
    *) POOL_GH=$key pool_gh "$@" ;;
  esac
}

answers() { timeout 30 ssh -o BatchMode=yes -o ConnectTimeout=15 "macpool-$1" true 2>/dev/null </dev/null; }

slot() { [[ ${1:-} =~ ^$SLOT_RE$ ]] || die "machine number must be 1-$MAX"; }

start() {
  local count=${1:-} hours=${2:-2} busy free=() n deadline
  [[ $count =~ ^$SLOT_RE$ ]] || die "usage: macpool.sh start N [HOURS] (N 1-$MAX)"
  [[ $hours =~ ^[1-5]$ ]] || die "HOURS must be 1-5"
  # One start at a time on this controller, and a machine that was just started is taken before its tunnel is up:
  # two worktrees starting seconds apart otherwise pick the same numbers.
  mkdir -p "$CLAIMS"
  exec 9>"$CLAIMS/lock"
  echo "macpool: waiting for the start lock…" >&2
  flock -w 60 9 || die "start lock held by another start for >60s"
  busy=$(up; pending; find "$CLAIMS" -regextype posix-extended -regex ".*/$SLOT_RE" -mmin -15 -printf '%f\n')
  local key span _ ranges
  ranges=$(pool_ranges)
  while read -r key span _; do # only slots whose runner repository this controller has
    for n in $(seq "${span%-*}" "${span#*-}"); do grep -qx "$n" <<<"$busy" || free+=("$n"); done
  done <<<"$ranges"
  [ "${#free[@]}" -ge "$count" ] || die "only ${#free[@]} of $MAX machines are free (macpool.sh list)"
  free=("${free[@]:0:count}")
  for n in "${free[@]}"; do ssh-keygen -q -R "[127.0.0.1]:$((22300 + n))" -f "$KNOWN" >/dev/null 2>&1 || true; done
  echo "macpool: dispatching the GitHub workflow for slots ${free[*]} (holding the start lock)…" >&2
  # One dispatch per runner repository that has some of these slots.
  local batch started=()
  while read -r key span _ <&3; do
    batch=()
    for n in "${free[@]}"; do [ "$n" -lt "${span%-*}" ] || [ "$n" -gt "${span#*-}" ] || batch+=("$n"); done
    [ ${#batch[@]} -gt 0 ] || continue
    # bounded: a hung GitHub call must not hold the start lock forever
    HERE="$HERE" POOL=macpool timeout 60 bash -c "$(declare -f pool_off pool_gh pool_range_gh); pool_range_gh \"\$@\"" _ "$key" workflow run macpool.yml -f slots="$(IFS=,; echo "${batch[*]}")" -f hours="$hours" >/dev/null ||
      die "GitHub did not take the workflow dispatch for slots ${batch[*]} within 60 s (or it failed); already started: ${started[*]:-none}. gh run list --workflow macpool.yml"
    # Dated at the lease's end, so the age check above keeps the slot for its owner until then (stop and release remove it).
    for n in "${batch[@]}"; do echo "$OWNER" > "$CLAIMS/$n"; touch -d "+$hours hours" "$CLAIMS/$n"; pool_lease_note "$n" "$hours"; done
    started+=("${batch[@]}")
  done 3<<<"$ranges"
  flock -u 9
  pool_revoke "${free[@]}" || echo "macpool: could not revoke the previous machine records of ${free[*]}; sweep retries" >&2 # leftovers of the runner that held these slots
  echo "started machines ${free[*]} for ${hours} h; waiting for SSH (about 3 minutes)" >&2
  echo "macpool: waiting for SSH on slots ${free[*]}…" >&2
  deadline=$((SECONDS + 900))
  for n in "${free[@]}"; do
    until answers "$n"; do
      [ $SECONDS -lt $deadline ] || die "macpool-$n did not answer within 15 minutes: gh run list --workflow macpool.yml"
      sleep 10
    done
    echo "macpool-$n"
  done
}

owner() { cat "$CLAIMS/$1" 2>/dev/null || true; }

# The unfinished jobs of one macpool.yml run of this repository: "NAME|LABELS" each.
run_jobs() {
  pool_bs_gh "$BLACKSMITH_LABEL" api "repos/{owner}/{repo}/actions/runs/$1/jobs?per_page=100" \
    --jq '.jobs[] | select(.status != "completed") | "\(.name)|\(.labels | join(","))"' </dev/null
}

# Cancels each run whose every unfinished job is a Blacksmith job of machine N, which destroys its VM at once. A GitHub
# Mac, another slot, or a run that also holds one is never touched. Non-zero: GitHub could not be asked or did not cancel.
destroy() {
  local n=${1:-} ids id jobs line mine other found='' rc=0
  slot "$n"
  ids=$(pool_bs_gh "$BLACKSMITH_LABEL" run list --workflow macpool.yml --limit 100 --json databaseId,status \
    --jq '.[] | select(.status != "completed") | "\(.databaseId)|"' </dev/null) || die "cannot list the runs: macpool-$n may still be running"
  while IFS='|' read -r id _ <&3; do
    [[ $id =~ ^[0-9]+$ ]] || continue
    jobs=$(run_jobs "$id") || { rc=1; continue; }
    mine='' other=''
    while IFS= read -r line; do
      [ -n "$line" ] || continue
      if [[ ${line%%|*} == "macpool-$n" && ${line,,} == *'|'*blacksmith* ]]; then mine=1; else other=1; fi
    done <<<"$jobs"
    [ -n "$mine" ] && [ -z "$other" ] || continue
    [ -n "$found" ] || pool_revoke "$n" || echo "macpool: could not revoke the machine records of $n; sweep retries" >&2
    found=1
    if pool_bs_gh "$BLACKSMITH_LABEL" run cancel "$id" >/dev/null </dev/null; then echo "macpool-$n: cancelled run $id, its VM ends"
    else rc=1; fi
  done 3<<<"$ids"
  [ "$rc" = 0 ] || die "could not make sure macpool-$n is destroyed: run macpool.sh destroy $n again (it ends by itself after 20 idle minutes)"
  if [ -n "$found" ]; then
    : > "$CLAIMS/$n.ondemand"
    : > "$CLAIMS/$n"
    touch -d '1 hour ago' "$CLAIMS/$n" # free for the next request at once
  fi
}

# One Blacksmith Mac, up within about a minute. $CLAIMS/N.ondemand (its lease end) keeps `runner take macpool` off it.
ondemand() {
  local hours=${1:-2} wait=${POOL_ONDEMAND_WAIT:-240} busy n pick='' deadline
  [[ $hours =~ ^[1-3]$ ]] || die "usage: macpool.sh ondemand [HOURS] (1-3)"
  pool_off linuxpool-gh || die "on-demand Macs use slots 1-5, which are the linuxpool-gh account's unless it is switched off"
  mkdir -p "$CLAIMS"
  exec 9>"$CLAIMS/lock"
  flock -w 60 9 || die "start lock held by another start for >60s"
  busy=$(up && pending && find "$CLAIMS" -regextype posix-extended -regex ".*/$SLOT_RE" -mmin -15 -printf '%f\n') ||
    die "cannot see which slots are free: nothing requested"
  for n in 1 2 3 4 5; do grep -qx "$n" <<<"$busy" || { pick=$n; break; }; done
  [ -n "$pick" ] || die "all 5 on-demand slots are in use (runner board)"
  ssh-keygen -q -R "[127.0.0.1]:$((22300 + pick))" -f "$KNOWN" >/dev/null 2>&1 || true
  HERE="$HERE" timeout 60 bash -c "$(declare -f pool_bs_gh); pool_bs_gh \"\$@\"" _ "$BLACKSMITH_LABEL" \
    workflow run macpool.yml -f slots="$pick" -f hours="$hours" >/dev/null || die "GitHub did not take the workflow dispatch"
  echo "$OWNER" > "$CLAIMS/$pick"
  pool_lease_note "$pick" "$hours"
  echo $(($(date +%s) + hours * 3600)) > "$CLAIMS/$pick.ondemand"
  flock -u 9
  # From here on a paid VM is on its way: leaving without it destroys it. Its job may not be listed for some seconds.
  trap 'destroy "$pick" >&2; exit 130' INT TERM HUP
  pool_revoke "$pick" >&2 || echo "macpool: could not revoke the previous machine records of $pick; sweep retries" >&2
  echo "macpool: waiting for SSH on the Blacksmith Mac macpool-$pick…" >&2
  deadline=$((SECONDS + wait))
  until answers "$pick"; do
    if [ $SECONDS -ge $deadline ]; then
      (destroy "$pick") >&2 || true
      die "macpool-$pick did not answer within $wait s and was cancelled: gh run list --workflow macpool.yml"
    fi
    sleep 5
  done
  trap - INT TERM HUP
  echo "macpool-$pick"
}

stop() { # only machines this caller started: another worktree's checks are running on the others
  # Machines stay up for the next lane; POOL_END=1 really ends one.
  if [ "${POOL_END:-}" != 1 ]; then release "$@"; return; fi
  local n rc=0 targets=("$@")
  [ $# -gt 0 ] || for n in $(up); do [ "$(owner "$n")" != "$OWNER" ] || targets+=("$n"); done
  for n in "${targets[@]}"; do
    slot "$n"
    [ "$(owner "$n")" = "$OWNER" ] || die "macpool-$n was not started by you ($OWNER) but by: $(owner "$n")"
    pool_revoke "$n" || rc=1 # the records go first: they stay online until the heartbeat times out after the runner ends
    ssh -o BatchMode=yes -o ConnectTimeout=15 "macpool-$n" 'touch /tmp/macpool-stop' </dev/null ||
      die "macpool-$n did not answer; it ends by itself after its hours"
    rm -f "$CLAIMS/$n"
    echo "macpool-$n stopping"
  done
  return $rc
}

release() { # the next worktree adopts it: reuse takes seconds, a new runner minutes plus GitHub's queue
  local n rc=0
  [ $# -gt 0 ] || die "name the machine numbers to release"
  for n in "$@"; do
    slot "$n"
    [ "$(owner "$n")" = "$OWNER" ] || die "macpool-$n was not started by you ($OWNER) but by: $(owner "$n")"
    pool_revoke "$n" || rc=1 # your throwaway machines end with your claim; the next worktree pairs its own
    rm -f "$CLAIMS/$n"; echo "macpool-$n released"
  done
  return $rc
}

adopt() {
  local n
  mkdir -p "$CLAIMS"
  exec 9>"$CLAIMS/lock"; flock 9
  for n in ${1:-$(up)}; do
    slot "$n"
    [[ $(owner "$n") =~ ^($KEEP_OWNER)?$ ]] && answers "$n" || continue
    echo "$OWNER" > "$CLAIMS/$n"; rm -f "$CLAIMS/$n.machines"; echo "macpool-$n"; return
  done
  die "no running unclaimed machine (macpool.sh list); use macpool.sh start 1"
}

record() { # a machine id paired on a runner you hold
  local n=${1:-}
  slot "$n"
  [ "$(owner "$n")" = "$OWNER" ] || die "macpool-$n was not started by you ($OWNER) but by: $(owner "$n")"
  pool_record "$n" "${2:-}"
}

sweep() { # runners that are not up (lease over) leave their machine records online until the heartbeat times out
  local ups busy dead=() n
  mkdir -p "$CLAIMS"
  # A caller may run this with errexit off (keep does): without the jump host's answer every slot would look dead.
  ups=$(up) || return 1
  busy=$(echo "$ups"; pending; find "$CLAIMS" -regextype posix-extended -regex ".*/$SLOT_RE" -mmin -15 -printf '%f\n') # a runner still starting is not dead
  for n in $(seq "$MAX"); do grep -qx "$n" <<<"$busy" || dead+=("$n"); done
  pool_revoke "${dead[@]}"
}

command=${1:-}
[ $# -gt 0 ] && shift
case "$command" in
  start) configure; start "$@" ;;
  list) configure; for n in $(up); do echo "macpool-$n  $(owner "$n")"; done ;;
  ssh) configure; slot "${1:-}"; n=$1; shift; exec ssh "macpool-$n" "$@" ;;
  stop) configure; stop "$@" ;;
  release) configure; release "$@" ;;
  adopt) configure; adopt "$@" ;;
  record) configure; record "$@" ;;
  sweep) configure; sweep ;;
  ondemand) configure; ondemand "$@" ;;
  destroy) configure; destroy "$@" ;;
  keep) configure; pool_keep "$@" ;;
  *) sed -n '2,17p' "$0" | sed 's/^# \{0,1\}//'; exit 2 ;;
esac
