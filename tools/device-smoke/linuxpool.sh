#!/usr/bin/env bash
# Temporary Linux test hosts on GitHub-hosted runners (.github/workflows/linuxpool.yml), see README.md.
# Same design as winpool.sh (and the same controller key and tunnel secrets), on its own ports 22401-22480.
#
#   linuxpool.sh ondemand [HOURS]  one paid Blacksmith Linux host (lease HOURS 1-3, default 2): `runner take --blacksmith`
#   linuxpool.sh destroy N       cancel the Blacksmith run behind host N; does nothing to any other (`runner free`)
#   linuxpool.sh start N [HOURS]   start N machines (HOURS 1-5, default 2), wait until SSH answers, print their targets
#   linuxpool.sh keep N [HOURS]    keep N runners up while work needs them (HOURS default 5): start it with pools-keep.sh
#   linuxpool.sh list              machines whose tunnel is up, and who started them
#   linuxpool.sh ssh N [COMMAND]   SSH into machine N
#   linuxpool.sh stop N...           hand machines back (they stay up for the next lane; POOL_END=1 really ends one)
#   linuxpool.sh release N...      give up your claim but leave the machine running for the next worktree
#   linuxpool.sh adopt [N]         claim a running machine nobody claims (default: the first one), print its target
#   linuxpool.sh record N ID       remember a machine id paired on machine N (optional: revokes also find machines by name)
#   linuxpool.sh plan N            print which owner account takes which slot for `start N` and how many can run at once (local files only)
#   linuxpool.sh sweep             revoke the machine records of machines that are no longer up (keep runs it at its start and exit)
#
# Machine N is the SSH host linuxpool-N: user runner (passwordless sudo, Go, gcc, postgres:17 on 127.0.0.1), reached through the jump host's loopback port
# 22400+N with the key ~/.ssh/winpool_controller. "You" is your worktree (or LINUXPOOL_OWNER): every worktree starts its
# machines from this one controller, which is where the start lock and the owner records live.
set -euo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)

JUMP=${WINPOOL_JUMP:-$(python3 "$(dirname "$0")/dev_targets.py" pool_jump)}
[ -n "$JUMP" ] || { echo 'linuxpool: configure pool_jump in the local development targets' >&2; exit 2; }
MAX=80 # about 20 jobs run at once per repository owner: 80 hosts need four owner accounts (plan 80 says which exist)
OWNER_JOBS=20
PRIMARY_MAX=20 # the default runner repository's tunnel key serves 1-20; 21-80 start only with POOL_GH set
SLOT_RE='([1-9]|[1-7][0-9]|80)' # 1-MAX
CONF=$HOME/.ssh/linuxpool.conf
KNOWN=$HOME/.ssh/linuxpool_known_hosts
PORT_BASE=22400
CLAIMS=$HOME/.ssh/linuxpool-claims # N: who started machine N
OWNER=${LINUXPOOL_OWNER:-$(git -C "$(dirname "$0")" rev-parse --show-toplevel)}

POOL=linuxpool
POOL_KEYS='winpool-gh linuxpool-org-gh linuxpool-4-gh' # the named runner repositories (POOL_GH), one owner account each
declare -A KEY_SLOTS=([winpool-gh]=21-40 [linuxpool-org-gh]=41-60 [linuxpool-4-gh]=61-80) # their slots unless <key>.slots says otherwise
. "$HERE/pool_revoke.sh" # the end of a runner revokes its Paperboat machine records first
. "$HERE/pool_keep.sh"
. "$HERE/pool_ondemand.sh"
BLACKSMITH_LABEL=blacksmith-4vcpu-ubuntu-2404 # GitHub's ubuntu-latest has 4 vCPUs
ONDEMAND_SLOTS="$(seq -s ' ' 1 20) $(seq -s ' ' 21 32) $(seq -s ' ' 41 52) $(seq -s ' ' 61 80) $(seq -s ' ' 33 40) $(seq -s ' ' 53 60)" # 61-80 (tested live 12-05: SSH answers) and 33-40, 53-60 (GitHub-hosted starts use them first; free here): all 80 slots; 1-20: the linuxpool-gh account's, while it is switched off; 21-32 and 41-52 are never keep's (it starts from 40 and 60 down, 8 each) and run in this repository like 1-20 (tested live 12-02)
ondemand_check() { pool_off linuxpool-gh || die "on-demand Linux hosts use slots 1-20, which are the linuxpool-gh account's unless it is switched off"; }

die() { echo "linuxpool: $*" >&2; exit 1; }

# Writes the linuxpool-N hosts and makes ~/.ssh/config include them: the checks pass only a host name to ssh.
configure() {
  [ -f "$HOME/.ssh/winpool_controller" ] || die "missing ~/.ssh/winpool_controller (its public half is the repository variable WINPOOL_CONTROLLER_PUBKEY)"
  {
    # Every runner is a new machine with a new host key: kept in its own file, forgotten at each start.
    printf 'Host linuxpool-*\n  HostName 127.0.0.1\n  User runner\n  ProxyJump %s\n  IdentityFile ~/.ssh/winpool_controller\n' "$JUMP"
    printf '  IdentitiesOnly yes\n  UserKnownHostsFile %s\n  StrictHostKeyChecking accept-new\n' "$KNOWN"
    for n in $(seq "$PRIMARY_MAX"); do printf 'Host linuxpool-%d\n  Port %d\n' "$n" $((22400 + n)); done
  } > "$CONF"
  { # 21-30 in their own file: an older copy of this script rewrites linuxpool.conf with 1-20 only
    printf 'Host linuxpool-2[1-9] linuxpool-30\n  HostName 127.0.0.1\n  User runner\n  ProxyJump %s\n  IdentityFile ~/.ssh/winpool_controller\n' "$JUMP"
    printf '  IdentitiesOnly yes\n  UserKnownHostsFile %s\n  StrictHostKeyChecking accept-new\n' "$KNOWN"
    for n in $(seq $((PRIMARY_MAX + 1)) 30); do printf 'Host linuxpool-%d\n  Port %d\n' "$n" $((22400 + n)); done
  } > "${CONF%.conf}-ext.conf"
  { # 31-60 likewise: the 30-slot copy rewrites both files above
    printf 'Host linuxpool-3? linuxpool-4? linuxpool-5? linuxpool-60\n  HostName 127.0.0.1\n  User runner\n  ProxyJump %s\n  IdentityFile ~/.ssh/winpool_controller\n' "$JUMP"
    printf '  IdentitiesOnly yes\n  UserKnownHostsFile %s\n  StrictHostKeyChecking accept-new\n' "$KNOWN"
    for n in $(seq 31 60); do printf 'Host linuxpool-%d\n  Port %d\n' "$n" $((22400 + n)); done
  } > "${CONF%.conf}-60.conf"
  { # 61-MAX likewise: the 60-slot copy rewrites the three files above
    printf 'Host linuxpool-6[1-9] linuxpool-7? linuxpool-80\n  HostName 127.0.0.1\n  User runner\n  ProxyJump %s\n  IdentityFile ~/.ssh/winpool_controller\n' "$JUMP"
    printf '  IdentitiesOnly yes\n  UserKnownHostsFile %s\n  StrictHostKeyChecking accept-new\n' "$KNOWN"
    for n in $(seq 61 "$MAX"); do printf 'Host linuxpool-%d\n  Port %d\n' "$n" $((22400 + n)); done
  } > "${CONF%.conf}-80.conf"
  touch "$HOME/.ssh/config" && chmod 600 "$HOME/.ssh/config" "$CONF"
  grep -qxF 'Include linuxpool.conf' "$HOME/.ssh/config" || sed -i '1i Include linuxpool.conf' "$HOME/.ssh/config"
  chmod 600 "${CONF%.conf}-ext.conf"
  grep -qxF 'Include linuxpool-ext.conf' "$HOME/.ssh/config" || sed -i '1i Include linuxpool-ext.conf' "$HOME/.ssh/config"
  chmod 600 "${CONF%.conf}-60.conf"
  grep -qxF 'Include linuxpool-60.conf' "$HOME/.ssh/config" || sed -i '1i Include linuxpool-60.conf' "$HOME/.ssh/config"
  chmod 600 "${CONF%.conf}-80.conf"
  grep -qxF 'Include linuxpool-80.conf' "$HOME/.ssh/config" || sed -i '1i Include linuxpool-80.conf' "$HOME/.ssh/config"
}

up() { # machine numbers whose tunnel port listens on the jump host
  local listening
  listening=$(timeout 30 ssh -o BatchMode=yes -o ConnectTimeout=15 "$JUMP" 'ss -ltnH') || die "cannot reach the jump host $JUMP"
  grep -oE '127\.0\.0\.1:224(0[1-9]|[1-7][0-9]|80) ' <<<"$listening" | sed -E 's/.*:224([0-9]{2}) /\1/; s/^0//' | sort -n || true
}

# keep's slot ranges: 1-20 in the default runner repository, and each named one this controller has a range for.
pool_ranges() {
  local g conf
  pool_off linuxpool-gh || echo "- 1-$PRIMARY_MAX asc"
  for g in $POOL_KEYS; do
    conf=$HOME/.config/paperboat-dev/$g
    if [ -s "$conf.repo" ] && [ -s "$conf.slots" ] && [[ $(<"$conf.slots") =~ ^$SLOT_RE-$SLOT_RE$ ]]; then
      echo "$g $(<"$conf.slots") desc"
    fi
  done
}

pool_range_gh() {
  local g=$1
  shift
  if [ "$g" = bs ]; then pool_bs_gh "$BLACKSMITH_LABEL" "$@"; return; fi
  [ "$g" != - ] || g=
  POOL_GH=$g pool_gh "$@"
}

answers() { timeout 30 ssh -o BatchMode=yes -o ConnectTimeout=15 "linuxpool-$1" true 2>/dev/null </dev/null; }

slot() { [[ ${1:-} =~ ^$SLOT_RE$ ]] || die "machine number must be 1-$MAX"; }

# plan N: which owner account takes which slot for `start N`, from the local configuration only: no GitHub, no host.
# An owner runs OWNER_JOBS jobs at once, however many runner repositories or slot ranges it has, so its slots beyond
# that are left out. A range counts once its runner repository is configured and not switched off.
plan() {
  local count=${1:-} conf=$HOME/.config/paperboat-dev key range first last o why cap taken=0 shown owner_n
  local -A used=() num=()
  [[ $count =~ ^$SLOT_RE$ ]] || die "usage: linuxpool.sh plan N (N 1-$MAX)"
  echo "linuxpool plan for start $count (local configuration only; GitHub and the hosts are not contacted)"
  printf '%-7s %-17s %-6s %-12s %s\n' slots key owner ports state
  for key in linuxpool-gh $POOL_KEYS; do
    if [ "$key" = linuxpool-gh ]; then range=1-$PRIMARY_MAX; else range=$(cat "$conf/$key.slots" 2>/dev/null || echo "${KEY_SLOTS[$key]}"); fi
    why=''
    [[ $range =~ ^$SLOT_RE-$SLOT_RE$ ]] || die "$conf/$key.slots: not FIRST-LAST (slots 1-$MAX)"
    first=${range%-*} last=${range#*-}
    if [ ! -s "$conf/$key.repo" ]; then why="not configured (no $key.repo)"
    elif pool_off "$key"; then why="switched off ($key.off)"
    else
      o=$(cut -d/ -f1 "$conf/$key.repo")
      [ -n "${num[$o]:-}" ] || num[$o]=$((${#num[@]} + 1))
      owner_n=${num[$o]}
      cap=$(pool_keep_cap "$([ "$key" = linuxpool-gh ] && echo - || echo "$key")")
      shown=$((last - first + 1))
      [ "$shown" -le $((OWNER_JOBS - ${used[$o]:-0})) ] || shown=$((OWNER_JOBS - ${used[$o]:-0}))
      [ "$shown" -le $((count - taken)) ] || shown=$((count - taken))
      used[$o]=$((${used[$o]:-0} + shown)) taken=$((taken + shown))
      why="ready, $shown of $((last - first + 1)) slots used${cap:+ (keep cap $cap)}"
    fi
    printf '%-7s %-17s %-6s %-12s %s\n' "$range" "$key" "${owner_n:+#$owner_n}" "$((PORT_BASE + first))-$((PORT_BASE + last))" "$why"
    owner_n=''
  done
  for o in "${!used[@]}"; do echo "owner #${num[$o]}: ${used[$o]} slots (limit $OWNER_JOBS at once)"; done | sort
  echo "can run at once: $taken of $count"
  [ "$taken" -ge "$count" ] || echo "short by $((count - taken)): each owner account runs $OWNER_JOBS jobs at once, so $count hosts need $(((count + OWNER_JOBS - 1) / OWNER_JOBS)) enabled owner accounts with a runner repository, a tunnel key and a slot range"
}

start() {
  local count=${1:-} hours=${2:-2} busy free=() n deadline
  [[ $count =~ ^$SLOT_RE$ ]] || die "usage: linuxpool.sh start N [HOURS] (N 1-$MAX)"
  [[ $hours =~ ^[1-5]$ ]] || die "HOURS must be 1-5"
  # One start at a time on this controller, and a machine that was just started is taken before its tunnel is up:
  # two worktrees starting seconds apart otherwise pick the same numbers.
  mkdir -p "$CLAIMS"
  exec 9>"$CLAIMS/lock"
  echo "linuxpool: waiting for the start lock…" >&2
  flock -w 60 9 || die "start lock held by another start for >60s"
  busy=$(up; find "$CLAIMS" -regextype posix-extended -regex ".*/$SLOT_RE" -mmin -15 -printf '%f\n')
  # A named runner repository (POOL_GH) takes only the slots its tunnel key allows, FIRST-LAST in <POOL_GH>.slots next
  # to its .repo file (without one: KEY_SLOTS), high numbers first.
  local order range=1-30 ranges=$HOME/.config/paperboat-dev/${POOL_GH:-}.slots
  if [ -z "${POOL_GH:-}" ]; then order=$(seq "$PRIMARY_MAX")
  else
    range=${KEY_SLOTS[$POOL_GH]:-1-30}
    [ ! -f "$ranges" ] || range=$(<"$ranges")
    [[ $range =~ ^$SLOT_RE-$SLOT_RE$ ]] || die "$ranges: not FIRST-LAST (slots 1-$MAX)"
    order=$(seq "${range#*-}" -1 "${range%-*}")
  fi
  for n in $order; do grep -qx "$n" <<<"$busy" || free+=("$n"); done
  [ "${#free[@]}" -ge "$count" ] || die "only ${#free[@]} of $MAX machines are free (linuxpool.sh list)"
  free=("${free[@]:0:count}")
  for n in "${free[@]}"; do ssh-keygen -q -R "[127.0.0.1]:$((22400 + n))" -f "$KNOWN" >/dev/null 2>&1 || true; done
  echo "linuxpool: dispatching the GitHub workflow for slots ${free[*]} (holding the start lock)…" >&2
  # bounded: a hung GitHub call must not hold the start lock forever
  POOL_GH="${POOL_GH:-}" POOL=linuxpool timeout 60 bash -c "$(declare -f pool_off pool_gh pool_ref); pool_gh \"\$@\"" _ workflow run linuxpool.yml -f slots="$(IFS=,; echo "${free[*]}")" -f hours="$hours" >/dev/null || die "GitHub did not take the workflow dispatch within 60 s (or it failed): gh run list --workflow linuxpool.yml"
  for n in "${free[@]}"; do echo "$OWNER" > "$CLAIMS/$n"; pool_lease_note "$n" "$hours"; done
  flock -u 9
  pool_revoke "${free[@]}" || echo "linuxpool: could not revoke the previous machine records of ${free[*]}; sweep retries" >&2 # leftovers of the runner that held these slots
  echo "started machines ${free[*]} for ${hours} h; waiting for SSH (about 2 minutes)" >&2
  echo "linuxpool: waiting for SSH on slots ${free[*]}…" >&2
  deadline=$((SECONDS + 900))
  for n in "${free[@]}"; do
    until answers "$n"; do
      [ $SECONDS -lt $deadline ] || die "linuxpool-$n did not answer within 15 minutes: gh run list --workflow linuxpool.yml"
      sleep 10
    done
    echo "linuxpool-$n"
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
    [ "$(owner "$n")" = "$OWNER" ] || die "linuxpool-$n was not started by you ($OWNER) but by: $(owner "$n")"
    pool_revoke "$n" || rc=1 # the records go first: they stay online until the heartbeat times out after the runner ends
    ssh -o BatchMode=yes -o ConnectTimeout=15 "linuxpool-$n" 'touch /tmp/linuxpool-stop' </dev/null ||
      die "linuxpool-$n did not answer; it ends by itself after its hours"
    rm -f "$CLAIMS/$n"
    echo "linuxpool-$n stopping"
  done
  return $rc
}

release() { # the next worktree adopts it: reuse takes seconds, a new runner minutes plus GitHub's queue
  local n rc=0
  [ $# -gt 0 ] || die "name the machine numbers to release"
  for n in "$@"; do
    slot "$n"
    [ "$(owner "$n")" = "$OWNER" ] || die "linuxpool-$n was not started by you ($OWNER) but by: $(owner "$n")"
    pool_revoke "$n" || rc=1 # your throwaway machines end with your claim; the next worktree pairs its own
    rm -f "$CLAIMS/$n"; echo "linuxpool-$n released"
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
    echo "$OWNER" > "$CLAIMS/$n"; rm -f "$CLAIMS/$n.machines"; echo "linuxpool-$n"; return
  done
  die "no running unclaimed machine (linuxpool.sh list); use linuxpool.sh start 1"
}

record() { # a machine id paired on a runner you hold
  local n=${1:-}
  slot "$n"
  [ "$(owner "$n")" = "$OWNER" ] || die "linuxpool-$n was not started by you ($OWNER) but by: $(owner "$n")"
  pool_record "$n" "${2:-}"
}

sweep() { # runners that are not up (lease over) leave their machine records online until the heartbeat times out
  local ups busy dead=() n
  mkdir -p "$CLAIMS"
  # A caller may run this with errexit off (keep does): without the jump host's answer every slot would look dead.
  ups=$(up) || return 1
  busy=$(echo "$ups"; find "$CLAIMS" -regextype posix-extended -regex ".*/$SLOT_RE" -mmin -15 -printf '%f\n') # a runner still starting is not dead
  for n in $(seq "$MAX"); do grep -qx "$n" <<<"$busy" || dead+=("$n"); done
  pool_revoke "${dead[@]}"
}

command=${1:-}
[ $# -gt 0 ] && shift
case "$command" in
  start) configure; start "$@" ;;
  list) configure; for n in $(up); do echo "linuxpool-$n  $(owner "$n")"; done ;;
  ssh) configure; slot "${1:-}"; n=$1; shift; exec ssh "linuxpool-$n" "$@" ;;
  stop) configure; stop "$@" ;;
  release) configure; release "$@" ;;
  adopt) configure; adopt "$@" ;;
  record) configure; record "$@" ;;
  plan) plan "$@" ;;
  sweep) configure; sweep ;;
  keep) configure; pool_keep "$@" ;;
  ondemand) configure; ondemand "$@" ;;
  destroy) configure; destroy "$@" ;;
  *) sed -n '2,18p' "$0" | sed 's/^# \{0,1\}//'; exit 2 ;;
esac
