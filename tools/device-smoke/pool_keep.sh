# shellcheck shell=bash
# Sourced by linuxpool.sh, macpool.sh and winpool.sh: `<pool>.sh keep N [HOURS]` keeps N runners up while work needs them.
#
# Each round it counts the runners that are up with more than POOL_KEEP_LEAD (60 min: a golden cell needs 50) of lease left, plus the ones on
# their way, and starts what is missing, one workflow run per slot, spread over the pool's slot ranges. A slot that
# GitHub still has a job for (queued, pending or running) is never dispatched. A runner that is down, or still not up
# after POOL_KEEP_STUCK (20 min), is made up for. Only a request still waiting for a runner is ever cancelled: never a
# run with a running job, or with a slot somebody holds. keep never stops or releases a runner. It ends on `keep stop`,
# or when no runner it manages had a holder for POOL_KEEP_IDLE (20 min) and no free floor is set; any other end (a signal without `keep stop`, a
# failed command) is logged and exits non-zero, so pools-keep.sh restarts it.
# One instance per pool; `keep N` while it runs only changes the target and names the running pid.
#
# Free floor: a line "free N" in <pool>.caps keeps N hosts free besides the held ones (Linux: static free hosts count
# towards it) and keep then never ends for being idle. Range caps still limit it: a full cap logs "short by".
#
# A holder is an unexpired runner board lock (`runner board`), or a claim a worktree made with start or adopt. Claims
# naming the shared checkout are not holders: `runner take` writes them and `runner free` leaves them behind.
# When 3 or more managed runners are silent and they outnumber the answering ones, a round changes nothing.
#
# A held runner is made up for POOL_KEEP_HELD_LEAD (45 min) before its lease ends if that is more than POOL_KEEP_LEAD, and keep wants at least as many
# runners as are held, whatever N says.
#
# Other settings (seconds): POOL_KEEP_ABANDON (3600), the age at which a queued request is replaced even with no better
# range; POOL_KEEP_INTERVAL (120) between rounds, POOL_KEEP_GRACE (180) a silent runner may stay
# silent before it counts as dead, POOL_KEEP_SWEEP (600) between record sweeps (0: none). POOL_KEEP_SLOTS="3 4 9" limits
# keep to those slots: it counts, starts and looks for holders only there.
#
# The caller defines HERE, POOL, CLAIMS, KNOWN, PORT_BASE, MAX (KEEP_MAX when keep holds fewer slots than exist), up(), owner(), die(), sweep() and
#   pool_ranges            one line per slot range: KEY FIRST-LAST asc|desc (KEY "-" is the default runner repository)
#   pool_range_gh KEY ...  gh against that range's runner repository

KEEP_OWNER=pool-keep # the claim on a slot keep dispatched, removed once it is up: not a holder

# pool_lease_note SLOT HOURS: when this slot was dispatched and for how long (GitHub does not say how long a lease is).
pool_lease_note() { echo "$(date +%s) $2" > "$CLAIMS/$1.lease"; }

pool_keep_ist() { TZ=Asia/Kolkata date -d "@$1" +%H:%M; }

pool_keep_log() {
  local line log=${POOL_KEEP_LOG:-$HOME/.local/state/paperboat-dev/pool-keep.log}
  line="$(date -u +%FT%TZ) $POOL $*"
  mkdir -p "$(dirname "$log")"
  [ "$(stat -c %s "$log" 2>/dev/null || echo 0)" -lt 1000000 ] || mv -f "$log" "$log.1"
  echo "$line" >> "$log"
  echo "$line" >&2 || true
}

# pool_keep_say TOPIC MESSAGE: logs a standing condition once, again only when it changes (no line per round).
pool_keep_say() {
  [ "${KEEP_SAID[$1]:-}" = "$2" ] || pool_keep_log "$2"
  KEEP_SAID[$1]=$2
}

# Blacksmith runners (paid by the minute) are only asked for on demand (pool_ondemand.sh): their jobs carry the key "bs",
# take none of the main owner's jobs, and keep leaves their slots alone.
pool_bs_gh() { # LABEL ARGS...: gh against this repository; a dispatch names the Blacksmith runner
  local label=$1
  shift
  if [ "$1 ${2:-}" = 'workflow run' ]; then
    local ref; ref=$(cd "$HERE" && POOL_GH= POOL_REF_GH=gh pool_ref) || return 1
    set -- "$@" -f "runner=$label" --ref "$ref"
  fi
  (cd "$HERE" && gh "$@")
}

pool_keep_gh() { # KEY args...; "own" is the checkout's repository, where older copies of the scripts dispatch
  local key=$1; shift
  if [ "$key" = own ]; then gh "$@"; else pool_range_gh "$key" "$@"; fi
}

# Fills KEEP_JOBS (slot|status|created|started|run|repository key|run title) with every unfinished job of this pool in
# every runner repository, and KEEP_BAD with the keys of the repositories that could not be read.
pool_keep_scan() {
  local key keys list jobs id title name status created started labels jkey seen=' '
  KEEP_JOBS=() KEEP_BAD=' '
  keys=$(pool_ranges | cut -d' ' -f1)
  for key in $keys own; do
    [ "$key" != bs ] || continue # its runs are listed with "own", and told apart by their runner label
    if ! list=$(pool_keep_gh "$key" run list --workflow "$POOL.yml" --limit 200 --json databaseId,status,displayTitle \
      --jq '.[] | select(.status != "completed") | "\(.databaseId)|\(.displayTitle)"' 2>&1); then
      case $list in *'not found on the default branch'*) continue ;; esac # no such workflow there: nothing queued
      KEEP_BAD+="$key "
      continue
    fi
    while IFS='|' read -r id title; do
      [[ $id =~ ^[0-9]+$ ]] || continue
      [[ $seen != *" $id "* ]] || continue # two keys can name one repository
      if ! jobs=$(pool_keep_gh "$key" api "repos/{owner}/{repo}/actions/runs/$id/jobs?per_page=100" \
        --jq '.jobs[] | select(.status != "completed") | "\(.name)|\(.status)|\(.created_at)|\(.started_at // "")|\(.labels // [] | join(","))"'); then
        KEEP_BAD+="$key "
        continue
      fi
      seen+="$id "
      while IFS='|' read -r name status created started labels; do
        [[ $name =~ ^$POOL-([0-9]+)$ ]] || continue
        jkey=$key
        [[ ${labels,,} != *blacksmith* ]] || jkey=bs
        KEEP_JOBS+=("${BASH_REMATCH[1]}|$status|$created|$started|$id|$jkey|$title")
      done <<<"$jobs"
    done <<<"$list"
  done
}

pool_keep_board() { # "SLOT HOLDER" for each slot somebody holds on the runner board (tools/runner-board.sh)
  local tool=${PB_RUNNER:-$HOME/bin/runner} out
  [ -x "$tool" ] || return 0
  out=$("$tool" board) || return 1
  awk -v p="^$POOL-" '$1 ~ p && $3 == "held" {
    sub(/ \| lease .*/, ""); n = $1; sub(p, "", n); $1 = $2 = $3 = $4 = ""; sub(/^ +/, ""); print n " " $0 }' <<<"$out"
}

pool_keep_epoch() { date -d "$1" +%s 2>/dev/null; }

# pool_keep_lease_end SLOT [CREATED STARTED TITLE]: when the lease of the runner now on SLOT ends; nothing if unknown.
# With its GitHub job: the job's start plus the hours from the run title "(Nh)", else from the dispatch note that
# matches this job, else 5 (a shorter lease then ends unannounced and is replaced once the runner is down).
pool_keep_lease_end() {
  local n=$1 created=${2:-} started=${3:-} title=${4:-} at='' hours='' noted='' began made
  [ ! -f "$CLAIMS/$n.lease" ] || read -r at noted < "$CLAIMS/$n.lease" || true
  [[ $at =~ ^[0-9]+$ && $noted =~ ^[1-5]$ ]] || at='' noted=''
  if [ -z "$started" ]; then
    [ -z "$at" ] || [ $((at + noted * 3600)) -le "$(date +%s)" ] || echo $((at + noted * 3600))
    return 0
  fi
  began=$(pool_keep_epoch "$started") || return 0
  if [[ $title =~ \(([1-5])h\) ]]; then hours=${BASH_REMATCH[1]}
  elif [ -n "$at" ] && made=$(pool_keep_epoch "$created") && [ $((made - at)) -le 180 ] && [ $((at - made)) -le 180 ]; then hours=$noted
  fi
  echo $((began + ${hours:-5} * 3600))
}

# pool_keep_note_job SLOT END HOURS: the dispatch note as the runner's GitHub job shows it. The e2e golden claim reads
# only that note, which is wrong by the time the job queued and may be lost: it then says "lease end unknown" for a
# runner that is up. A note of the last 3 minutes is a dispatch GitHub may not list yet, and stays.
pool_keep_note_job() {
  local at='' noted=''
  [ ! -f "$CLAIMS/$1.lease" ] || read -r at noted < "$CLAIMS/$1.lease" || true
  if [[ $at =~ ^[0-9]+$ && $noted =~ ^[1-5]$ ]]; then
    [ $(($(date +%s) - at)) -ge 180 ] && [ $((at + noted * 3600)) != "$2" ] || return 0
  fi
  echo "$(($2 - $3 * 3600)) $3" > "$CLAIMS/$1.lease"
}

# pool_keep_on_demand SLOT: a Blacksmith runner was asked for on demand (pool_ondemand.sh): keep neither counts nor
# replaces it. Its mark covers the time GitHub does not list it yet.
pool_keep_on_demand() {
  local job end=''
  for job in ${KEEP_JOBS[@]+"${KEEP_JOBS[@]}"}; do
    [[ $job != "$1|"*"|bs|"* ]] || return 0
  done
  [ ! -s "$CLAIMS/$1.ondemand" ] || read -r end < "$CLAIMS/$1.ondemand" || true
  [[ $end =~ ^[0-9]+$ ]] && [ "$end" -gt "$(date +%s)" ] && pool_keep_recent "$1"
}

pool_keep_recent() { # SLOT: dispatched in the last 3 minutes, which GitHub may not list yet
  local at='' _
  [ -f "$CLAIMS/$1.lease" ] && read -r at _ < "$CLAIMS/$1.lease" && [[ $at =~ ^[0-9]+$ ]] && [ $(($(date +%s) - at)) -lt 180 ]
}

pool_keep_lane_claim() { # SLOT: claimed by a worktree of its own
  local o
  o=$(owner "$1")
  [ -n "$o" ] && [ "$o" != "$KEEP_OWNER" ] && [ "$o" != "$KEEP_SHARED" ]
}

# pool_keep_may_cancel KEY RUN SLOT...: asked again right before a cancel, as a job may have started or a lane may have
# taken a slot since the round began: the run has no running job and none of its slots is held. Unreadable means no.
pool_keep_may_cancel() {
  local key=$1 run=$2 jobs boarded n
  shift 2
  jobs=$(pool_keep_gh "$key" api "repos/{owner}/{repo}/actions/runs/$run/jobs?per_page=100" \
    --jq '.jobs[] | select(.status != "completed") | "\(.name)|\(.status)|\(.created_at)|\(.started_at // "")"') || return 1
  [[ $jobs != *'|in_progress|'* ]] || return 1
  boarded=$(pool_keep_board) || return 1
  for n in "$@"; do
    ! grep -q "^$n " <<<"$boarded" || return 1
    ! pool_keep_lane_claim "$n" || return 1
  done
}

# pool_keep_queue NOW KEY...: GitHub jobs still waiting for a runner, per runner repository (KEEP_JOBS), with the
# oldest one's age.
pool_keep_queue() {
  local now=$1 key job status created jkey count oldest at out='' seen=' '
  shift
  for key in "$@"; do
    [[ $seen != *" $key "* ]] || continue
    seen+="$key "
    count=0 oldest=0
    for job in "${KEEP_JOBS[@]}"; do
      IFS='|' read -r _ status created _ _ jkey _ <<<"$job"
      [ "$jkey" = "$key" ] && [ "$status" != in_progress ] || continue
      count=$((count + 1))
      at=$(pool_keep_epoch "$created") || continue
      [ $((now - at)) -le "$oldest" ] || oldest=$((now - at))
    done
    [ "$key" != - ] || key=default
    out+="$key=$count"
    [ "$count" = 0 ] || out+="(oldest $((oldest / 60))m)"
    out+=' '
  done
  echo "${out% }"
}

# The main owner, this repository's, also runs CI and releases. GitHub gives an owner 20 jobs at once, 5 of them macOS,
# whatever the repository: keep requests a runner there only while a job is free, and for a Mac only while that leaves
# 2 macOS free for builds and releases.
KEEP_MAIN_JOBS=20 KEEP_MAIN_MACS=5 KEEP_MAIN_SPARE=0 KEEP_MAIN_MAC_SPARE=${POOL_KEEP_MAIN_MAC_SPARE:-2}

pool_keep_conf_gh() { # NAME args...: gh against the runner repository <NAME>.repo of the local configuration
  local name=$1
  shift
  POOL_GH=$name pool_gh "$@"
}

pool_keep_repo() { # NAME GH...: sets KEEP_REPO[NAME]="OWNER OWNER/REPOSITORY" for the repository GH... talks to
  local name=$1 out
  shift
  [ -z "${KEEP_REPO[$name]:-}" ] || return 0
  out=$("$@" api 'repos/{owner}/{repo}' --jq '"\(.owner.login) \(.full_name)"' </dev/null) && [[ $out == *' '* ]] || return 1
  KEEP_REPO[$name]=$out
}

pool_keep_is_main() { # KEY: the runners of this slot range are the main owner's jobs; unknown counts as yes
  pool_keep_repo own gh && pool_keep_repo "range:$1" pool_keep_gh "$1" || return 0
  [ "${KEEP_REPO[range:$1]%% *}" = "${KEEP_REPO[own]%% *}" ]
}

# "NAME|STATUS|LABELS" of every job running or queued in the main owner's repositories: this one and any configured
# runner repository of the same owner, all workflows.
pool_keep_main_list() {
  local conf name main full ids id seen=' '
  local -a command
  pool_keep_repo own gh || return 1
  main=${KEEP_REPO[own]%% *}
  for conf in own linuxpool-gh winpool-gh linuxpool-org-gh linuxpool-4-gh; do
    if [ "$conf" = own ]; then name=own command=(gh)
    else
      [ -s "$HOME/.config/paperboat-dev/$conf.repo" ] && ! pool_off "$conf" || continue
      name=conf:$conf command=(pool_keep_conf_gh "$conf")
    fi
    pool_keep_repo "$name" "${command[@]}" || return 1
    [ "${KEEP_REPO[$name]%% *}" = "$main" ] || continue
    full=${KEEP_REPO[$name]#* }
    [[ $seen != *" $full "* ]] || continue
    seen+="$full "
    ids=$("${command[@]}" run list --limit 200 --json databaseId,status \
      --jq '.[] | select(.status != "completed") | "\(.databaseId)|"' </dev/null) || return 1
    while IFS='|' read -r id _; do
      [[ $id =~ ^[0-9]+$ ]] || continue
      "${command[@]}" api "repos/{owner}/{repo}/actions/runs/$id/jobs?per_page=100" \
        --jq '.jobs[] | select(.status == "in_progress" or .status == "queued") | "\(.name)|\(.status)|\(.labels | join(","))"' </dev/null || return 1
    done <<<"$ids"
  done
}

# Sets KEEP_MAIN_USED and KEEP_MAIN_MAC, both empty if unknown. The list is shared by the pools' keeps for
# KEEP_MAIN_TTL (it costs a request per run); requests they made that it may not show yet are noted in $KEEP_MAIN.sent
# and counted for 3 minutes. The caller holds $KEEP_MAIN.lock.
pool_keep_main_count() {
  local now=$1 cache=$KEEP_MAIN.jobs jobs name labels at used=0 mac=0 sent=''
  KEEP_MAIN_USED='' KEEP_MAIN_MAC=''
  if [ -f "$cache" ] && [ $((now - $(stat -c %Y "$cache"))) -lt "$KEEP_MAIN_TTL" ]; then jobs=$(<"$cache")
  else
    jobs=$(pool_keep_main_list) || return 0
    printf '%s' "$jobs" > "$cache"
  fi
  while IFS='|' read -r name _ labels; do
    [ -n "$name" ] && [[ $labels != *self-hosted* && ${labels,,} != *blacksmith* ]] || continue
    used=$((used + 1))
    [[ ${labels,,} != *macos* ]] || mac=$((mac + 1))
  done <<<"$jobs"
  if [ -f "$KEEP_MAIN.sent" ]; then
    while read -r at name; do
      [[ $at =~ ^[0-9]+$ ]] && [ $((now - at)) -lt 180 ] || continue
      sent+="$at $name"$'\n'
      [[ $'\n'$jobs != *$'\n'"$name|"* ]] || continue
      used=$((used + 1))
      [[ $name != macpool-* ]] || mac=$((mac + 1))
    done < "$KEEP_MAIN.sent"
    printf '%s' "$sent" > "$KEEP_MAIN.sent"
  fi
  KEEP_MAIN_USED=$used KEEP_MAIN_MAC=$mac
}

pool_keep_main_text() {
  if [ -z "$KEEP_MAIN_USED" ]; then echo "main owner usage unknown"
  else echo "main owner $KEEP_MAIN_USED/$KEEP_MAIN_JOBS jobs, $KEEP_MAIN_MAC/$KEEP_MAIN_MACS macOS"
  fi
}

# `runner board` shows this line.
pool_keep_main_note() { echo "$(pool_keep_main_text) (as of $(pool_keep_ist "$1") IST)" > "$KEEP_MAIN.usage"; }

pool_keep_main_room() { # sets KEEP_MAIN_ROOM: how many more runners of this pool the main owner can take
  local room macs
  KEEP_MAIN_ROOM=0
  [ -n "$KEEP_MAIN_USED" ] || return 0
  room=$((KEEP_MAIN_JOBS - KEEP_MAIN_SPARE - KEEP_MAIN_USED))
  if [ "$POOL" = macpool ]; then
    macs=$((KEEP_MAIN_MACS - KEEP_MAIN_MAC_SPARE - KEEP_MAIN_MAC))
    [ "$macs" -ge "$room" ] || room=$macs
  fi
  [ "$room" -le 0 ] || KEEP_MAIN_ROOM=$room
}

# pool_keep_cap KEY: how many jobs, running or waiting, keep may have in this slot range's repository: a line
# "KEY N" of <pool>.caps in the local configuration, read every round; nothing: no limit of keep's own.
pool_keep_cap() {
  local file=$HOME/.config/paperboat-dev/$POOL.caps key n
  [ -f "$file" ] || return 0
  while read -r key n _ || [ -n "$key" ]; do
    if [ "$key" = "$1" ] && [[ $n =~ ^[0-9]+$ ]]; then echo "$n"; return 0; fi
  done < "$file"
}

# Hosts without a lease (Azure and the other static ones) that the board shows free: they count towards the Linux floor.
pool_keep_static_free() {
  local tool=${PB_RUNNER:-$HOME/bin/runner} out
  [ "$POOL" = linuxpool ] && [ -x "$tool" ] && out=$("$tool" board) || { echo 0; return 0; }
  grep -cE '^(az-[a-z0-9-]+|pbvm2|pbvm3|hermes) +up +FREE' <<<"$out" || true
}

# One round. Sets KEEP_HELD to the number of managed runners with a holder, and KEEP_FREE to the floor of free ones.
# Returns 1 if the pool could not be read.
pool_keep_tick() {
  local target=$1 hours=$2 ups boarded boarded_slots holder now
  ups=$(up) || { pool_keep_say read "cannot read the jump host: nothing done"; return 1; }
  boarded=$(pool_keep_board) || { pool_keep_say read "cannot read the runner board: nothing done"; return 1; }
  pool_keep_scan
  # With one repository unread its requests on the way are unknown, and asking elsewhere would pile up: do nothing.
  if [ "$KEEP_BAD" != ' ' ]; then
    boarded=${KEEP_BAD// - / default }
    pool_keep_say read "cannot list the runs of repository key(s):${boarded% }: nothing done"
    return 1
  fi
  KEEP_SAID[read]=''
  boarded_slots=$(cut -d' ' -f1 <<<"$boarded")

  # The pools' keeps share the main owner's jobs: they count and request one at a time. The count takes a request per
  # run (about half a minute when busy), so it is made before the claim lock, which `start` waits only 60 s for.
  exec 5>>"$KEEP_MAIN.lock"
  flock -w 300 5 || { exec 5>&-; pool_keep_say read "the main owner lock stayed busy: nothing done"; return 1; }
  pool_keep_main_count "$(date +%s)"

  exec 9>"$CLAIMS/lock"
  flock -w 300 9 || { exec 5>&- 9>&-; pool_keep_say read "the claim lock stayed busy: nothing done"; return 1; }
  now=$(date +%s)

  local -A kind=() range=() free=() live=() full=() runof=() keyof=() why=() queued=() old=()
  local -a keys=()
  local -A unlisted=() caproom=()
  local key span order first last n job status created started run jkey title
  local running waiting rcreated rstarted rtitle wcreated wrun wkey held isup end age made lead want
  local fresh=0 coming=0
  KEEP_HELD=0
  while read -r key span order; do
    [ -n "$key" ] || continue
    [ -n "${live[$key]:-}" ] || { keys+=("$key"); live[$key]=0; full[$key]=0; } # a key may have several spans
    first=${span%-*} last=${span#*-}
    if [ "$order" = desc ]; then order=$(seq "$last" -1 "$first"); else order=$(seq "$first" "$last"); fi
    for n in $order; do
      if [ -n "${POOL_KEEP_SLOTS:-}" ]; then [[ " $POOL_KEEP_SLOTS " == *" $n "* ]] || continue; fi
      ! pool_keep_on_demand "$n" || continue
      range[$n]=$key
      running='' waiting='' rcreated='' rstarted='' rtitle='' wcreated='' wrun='' wkey=''
      for job in "${KEEP_JOBS[@]}"; do
        [[ $job == "$n|"* ]] || continue
        IFS='|' read -r _ status created started run jkey title <<<"$job"
        if [ "$status" = in_progress ]; then
          running=1 rcreated=$created rstarted=$started rtitle=$title
        else
          waiting=1 queued[$n]=$((${queued[$n]:-0} + 1))
          [[ -n $wcreated && ! $created < $wcreated ]] || { wcreated=$created wrun=$run wkey=$jkey; } # the oldest request
          made=$(pool_keep_epoch "$created") && [ $((now - made)) -ge 300 ] && full[$key]=$((full[$key] + 1))
        fi
      done
      isup=''; ! grep -qx "$n" <<<"$ups" || isup=1
      # N.dead tells `runner` that the job behind this slot has ended: it is down, GitHub has no unfinished job for it
      # and none was just asked for. Emptied as soon as any of that stops being true.
      if [ -z "$isup$running$waiting" ] && ! pool_keep_recent "$n"; then
        if [ ! -s "$CLAIMS/$n.dead" ] || [ "$CLAIMS/$n.lease" -nt "$CLAIMS/$n.dead" ]; then echo "$now" > "$CLAIMS/$n.dead"; fi
      elif [ -s "$CLAIMS/$n.dead" ]; then : > "$CLAIMS/$n.dead"
      fi
      held=''
      if grep -qx "$n" <<<"$boarded_slots"; then held=1
      elif pool_keep_lane_claim "$n" && { [ -n "$isup$running$waiting" ] || pool_keep_recent "$n"; }; then held=1
      fi
      [ -z "$held" ] || KEEP_HELD=$((KEEP_HELD + 1))

      if [ -n "$isup" ]; then
        unset "KEEP_DOWN[$n]"
        KEEP_SAID["lost-$n"]=''
        [ "$(owner "$n")" != "$KEEP_OWNER" ] || rm -f "$CLAIMS/$n" # it is up: free for runner take and adopt
        end=$(pool_keep_lease_end "$n" "$rcreated" "$rstarted" "$rtitle")
        # `runner board` shows this reading of the job until a newer dispatch note replaces it. Without the length in the
        # run title it is a guess, and the board goes by the dispatch note.
        if [ -n "$end" ] && [[ $rtitle =~ \(([1-5])h\) ]]; then
          [ -z "$rstarted" ] || pool_keep_note_job "$n" "$end" "${BASH_REMATCH[1]}" # before .end: `runner` reads the newer one
          echo "$end" > "$CLAIMS/$n.end"
        fi
        lead=$KEEP_LEAD # a held runner is made up for earlier, so its lane has time to move
        if [ -n "$held" ] && [ "$KEEP_HELD_LEAD" -gt "$lead" ]; then lead=$KEEP_HELD_LEAD; fi
        if [ -n "$end" ] && [ $((end - now)) -le "$lead" ]; then
          holder=$(sed -n "s/^$n //p" <<<"$boarded")
          if [ -z "$holder" ] && pool_keep_lane_claim "$n"; then holder="claim $(owner "$n")"; fi
          pool_keep_say "expiring-$n" "expiring $POOL-$n: lease ends $(pool_keep_ist "$end") IST, holder: ${holder:-none}"
        else KEEP_SAID["expiring-$n"]=''
        fi
        if [ -z "$end" ] || [ $((end - now)) -gt "$lead" ]; then kind[$n]=fresh
        elif [ -n "$waiting" ]; then kind[$n]=coming # its replacement is already queued behind it
        else kind[$n]=expiring why[$n]="lease ends in $(((end - now) / 60)) min"
        fi
      elif [ -n "$running" ]; then
        age=$((now - $(pool_keep_epoch "${rstarted:-$rcreated}" || echo "$now")))
        if [ "$age" -lt "$KEEP_STUCK" ]; then kind[$n]=coming; unset "KEEP_DOWN[$n]"
        else
          : "${KEEP_DOWN[$n]:=$now}" # one silent round is a tunnel reconnect
          if [ $((now - KEEP_DOWN[$n])) -lt "$KEEP_GRACE" ]; then kind[$n]=coming
          else # its job still runs, so it is never cancelled: what is missing goes to another slot
            kind[$n]=lost why[$n]="down, its job still runs"
            [ -z "$held" ] || why[$n]="down, but held"
            pool_keep_say "lost-$n" "$POOL-$n is ${why[$n]}: not cancelled"
          fi
        fi
      elif [ -n "$waiting" ]; then
        age=$((now - $(pool_keep_epoch "$wcreated" || echo "$now")))
        kind[$n]=coming
        if [ "$age" -ge "$KEEP_STUCK" ] && [ -z "$held" ]; then
          kind[$n]=stuck why[$n]="queued $((age / 60)) min" runof[$n]=$wrun keyof[$n]=$wkey
          [ "$age" -lt "$KEEP_ABANDON" ] || old[$n]=1
        fi
      elif pool_keep_recent "$n"; then kind[$n]=coming unlisted[$key]=$((${unlisted[$key]:-0} + 1))
      else
        kind[$n]=empty
        # Free to dispatch: nobody holds it on the board, and no start of the last 15 minutes claims it.
        if [ -z "$held" ] && { [ "$(owner "$n")" = "$KEEP_OWNER" ] ||
          [ -z "$(find "$CLAIMS" -maxdepth 1 -name "$n" -mmin -15)" ]; }; then
          free[$key]+="$n "
        fi
      fi
      case ${kind[$n]} in
        fresh) fresh=$((fresh + 1)); live[$key]=$((live[$key] + 1)) ;;
        coming) coming=$((coming + 1)); live[$key]=$((live[$key] + 1)) ;;
      esac
    done
  done < <(pool_ranges)

  # Held runners are all made up for when their leases end, however small the target: it never lets lanes' hosts run out.
  want=$target
  [ "$KEEP_HELD" -le "$want" ] || want=$KEEP_HELD
  # "free N" in <pool>.caps, read every round: N hosts nobody holds, whatever the target. Every held runner is wanted
  # on top, so a host taken, or one about to end, is made up for.
  KEEP_FREE=$(pool_keep_cap free)
  local floor=''
  if [ "${KEEP_FREE:-0}" -gt 0 ]; then
    local static extra
    static=$(pool_keep_static_free)
    extra=$((KEEP_FREE - static))
    [ "$extra" -ge 0 ] || extra=0
    [ $((KEEP_HELD + extra)) -le "$want" ] || want=$((KEEP_HELD + extra))
    floor=" free-floor=$KEEP_FREE static-free=$static"
  fi
  [ "$want" -le "${KEEP_MAX:-$MAX}" ] || want=${KEEP_MAX:-$MAX}

  # A range on the main owner without room has no free slot: nothing is requested there, nor moved there.
  local -A ismain=()
  pool_keep_main_room
  for key in "${keys[@]}"; do
    pool_keep_is_main "$key" || continue
    ismain[$key]=1
    [ "$KEEP_MAIN_ROOM" -gt 0 ] || free[$key]=''
  done
  # A capped range that has its number of jobs has no free slot either.
  local cap used jkey_of
  for key in "${keys[@]}"; do
    cap=$(pool_keep_cap "$key")
    [ -n "$cap" ] || continue
    used=${unlisted[$key]:-0}
    for job in "${KEEP_JOBS[@]}"; do
      IFS='|' read -r _ _ _ _ _ jkey_of _ <<<"$job"
      [ "$jkey_of" != "$key" ] || used=$((used + 1))
    done
    caproom[$key]=$((cap - used))
    [ "${caproom[$key]}" -gt 0 ] || free[$key]=''
  done

  # Many silent runners at once, outnumbering the ones that answer, is the jump host or tunnel side failing, not the
  # runners: cancelling would end healthy ones, and new ones would go silent the same way.
  local silent=0 answering=0
  for n in "${!kind[@]}"; do
    [ "${kind[$n]}" != lost ] || silent=$((silent + 1))
    ! grep -qx "$n" <<<"$ups" || answering=$((answering + 1))
  done
  if [ "$silent" -ge 3 ] && [ "$silent" -gt "$answering" ]; then
    pool_keep_main_note "$now"
    exec 5>&- 9>&-
    pool_keep_say mass "$silent runners are silent and only $answering answer: check the jump host and tunnels; nothing cancelled or started"
    return 0
  fi
  KEEP_SAID[mass]=''

  # A request that has waited too long is replaced only when another range has room and nothing queued (in the same queue
  # a new one would just go to the back), or once it is so old (POOL_KEEP_ABANDON) that GitHub will hardly start it.
  local other movable
  for n in "${!kind[@]}"; do
    [ "${kind[$n]}" = stuck ] || continue
    movable=${old[$n]:-}
    for other in "${keys[@]}"; do
      [ "$other" = "${range[$n]}" ] || [ "${full[$other]}" != 0 ] || [ -z "${free[$other]:-}" ] || movable=1
    done
    [ -n "$movable" ] || { kind[$n]=coming; coming=$((coming + 1)); }
  done

  # Cancel only a run whose every unfinished job is a movable request, when a runner is missing: a run can hold several
  # slots, and GitHub cannot cancel one of them.
  local -A done_run=() kept=()
  local slots blockers jrun left
  for n in "${!runof[@]}"; do
    run=${runof[$n]}
    [ -z "${done_run[$run]:-}" ] || continue
    [ "${kind[$n]}" = stuck ] && [ $((want - fresh - coming)) -gt 0 ] || continue
    done_run[$run]=1 slots='' blockers=''
    for job in "${KEEP_JOBS[@]}"; do
      IFS='|' read -r other _ _ _ jrun _ <<<"$job"
      [ "$jrun" = "$run" ] || continue
      if [ "${kind[$other]:-}" = stuck ]; then slots+="$other "; else blockers+="$other "; fi
    done
    if [ -n "$blockers" ]; then # it stays; what is missing is started on other slots
      pool_keep_say "run-$run" "run=$run stays (slot $n ${why[$n]}): GitHub cannot cancel one slot of a run, and its slots ${blockers% } are in use, still waiting or not managed here"
      continue
    fi
    if ! pool_keep_may_cancel "${keyof[$n]}" "$run" $slots; then
      pool_keep_log "run=$run not cancelled: a job in it now runs, a slot of it is held, or that could not be checked"
      for other in $slots; do kept[$other]=1; done
    elif pool_keep_gh "${keyof[$n]}" run cancel "$run" >/dev/null 2>&1; then
      pool_keep_log "cancel run=$run slots=${slots% } (${why[$n]}, no holder)"
      for other in $slots; do
        unset "KEEP_DOWN[$other]"
        # A request queued behind the cancelled run takes the slot over: it counts, so none is added.
        left=$((${queued[$other]:-0} - 1))
        [ "$left" -le 0 ] || kept[$other]=1
      done
    else
      pool_keep_log "cancel of run=$run failed (slots ${slots% })"
      for other in $slots; do kept[$other]=1; done
    fi
  done
  for n in "${!kept[@]}"; do coming=$((coming + 1)); done

  local best pick missing=$((want - fresh - coming)) started_slots=() reasons=''
  for n in "${!why[@]}"; do reasons+=" $POOL-$n ${why[$n]};"; done
  while [ "$missing" -gt 0 ]; do
    best=''
    for key in "${keys[@]}"; do # the range with the least queued, then the fewest runners of ours
      [ -n "${free[$key]:-}" ] || continue
      if [ -z "$best" ] || [ "${full[$key]}" -lt "${full[$best]}" ] ||
        { [ "${full[$key]}" -eq "${full[$best]}" ] && [ "${live[$key]}" -lt "${live[$best]}" ]; }; then best=$key; fi
    done
    [ -n "$best" ] || break
    if [ -n "${ismain[$best]:-}" ] && [ "$KEEP_MAIN_ROOM" -le 0 ]; then free[$best]=''; continue; fi
    if [ -n "${caproom[$best]:-}" ] && [ "${caproom[$best]}" -le 0 ]; then free[$best]=''; continue; fi
    pick=${free[$best]%% *}
    free[$best]=${free[$best]#* }
    ssh-keygen -q -R "[127.0.0.1]:$((PORT_BASE + pick))" -f "$KNOWN" >/dev/null 2>&1 || true
    if ! pool_range_gh "$best" workflow run "$POOL.yml" -f slots="$pick" -f hours="$hours" >/dev/null; then
      pool_keep_log "start of slot=$pick in range=$best failed"
      free[$best]=''
      continue
    fi
    echo "$KEEP_OWNER" > "$CLAIMS/$pick"
    pool_lease_note "$pick" "$hours"
    if [ -n "${ismain[$best]:-}" ]; then
      echo "$(date +%s) $POOL-$pick" >> "$KEEP_MAIN.sent"
      KEEP_MAIN_ROOM=$((KEEP_MAIN_ROOM - 1)) KEEP_MAIN_USED=$((KEEP_MAIN_USED + 1))
      [ "$POOL" != macpool ] || KEEP_MAIN_MAC=$((KEEP_MAIN_MAC + 1))
    fi
    live[$best]=$((live[$best] + 1)) missing=$((missing - 1))
    [ -z "${caproom[$best]:-}" ] || caproom[$best]=$((caproom[$best] - 1))
    started_slots+=("$pick")
    pool_keep_log "start slot=$pick range=$best hours=$hours (target=$target fresh=$fresh coming=$coming${reasons:+;$reasons})"
    coming=$((coming + 1))
  done
  local limited=''
  [ ${#ismain[@]} = 0 ] || [ "$KEEP_MAIN_ROOM" -gt 0 ] || limited=" (nothing more is requested on the main owner: $KEEP_MAIN_SPARE jobs and $KEEP_MAIN_MAC_SPARE macOS stay free there)"
  if [ "$missing" -gt 0 ]; then pool_keep_say short "short by $missing of $want: no slot is free to start$limited"; else KEEP_SAID[short]=''; fi
  pool_keep_main_note "$now"
  exec 5>&- 9>&-
  local summary
  summary="target=$target want=$want fresh=$fresh coming=$coming held=$KEEP_HELD$floor queued: $(pool_keep_queue "$now" "${keys[@]}" own)"
  pool_keep_log "status $summary; $(pool_keep_main_text)" # every round, so a target too small for what is held shows
  echo "$(pool_keep_ist "$now") IST $summary" > "$CLAIMS/keep.status" # the header of `runner board`
  if [ ${#started_slots[@]} -gt 0 ]; then # leftovers of the runners that held these slots
    pool_revoke "${started_slots[@]}" || pool_keep_log "could not revoke the previous machine records of ${started_slots[*]}; sweep retries"
  fi
  return 0
}

# pool_keep_sweep WHEN: revokes the machine records of runners that are gone. At the start and the exit of keep, so no
# timer is needed for it, and every POOL_KEEP_SWEEP seconds between.
pool_keep_sweep() {
  local out failed=''
  [ "$KEEP_SWEEP" != 0 ] || return 0
  out=$( (sweep) 6>&- 7>&- 2>&1) || failed=' failed'
  out=$(tr '\n' ' ' <<<"$out" | head -c 600)
  [ "$1" = periodic ] && [ -z "$failed" ] && [ -z "${out% }" ] || pool_keep_log "record cleanup ($1)$failed: ${out:-done}"
}

pool_keep_stop() {
  local pid
  exec 7>>"$CLAIMS/keep.lock"
  if flock -n 7; then echo "$POOL: keep is not running"; return 0; fi
  pid=$(cat "$CLAIMS/keep.pid")
  echo "$pid" > "$CLAIMS/keep.stop" # tells that keep this TERM is meant: after any other signal it exits non-zero
  kill -TERM "$pid"
  flock -w 600 7 || die "keep (pid $pid) did not exit within 10 minutes"
  echo "$POOL: keep stopped"
}

pool_keep() {
  local count=${1:-} hours=${2:-5}
  mkdir -p "$CLAIMS"
  [ "$count" != stop ] || { pool_keep_stop; return; }
  [[ $count =~ ^[1-9][0-9]?$ ]] && [ "$count" -le "${KEEP_MAX:-$MAX}" ] || die "usage: $POOL.sh keep N [HOURS] (N 1-${KEEP_MAX:-$MAX}) | keep stop"
  [[ $hours =~ ^[1-5]$ ]] || die "HOURS must be 1-5"
  KEEP_LEAD=${POOL_KEEP_LEAD:-3600} KEEP_IDLE=${POOL_KEEP_IDLE:-1200} KEEP_STUCK=${POOL_KEEP_STUCK:-1200}
  KEEP_GRACE=${POOL_KEEP_GRACE:-180} KEEP_INTERVAL=${POOL_KEEP_INTERVAL:-120} KEEP_SWEEP=${POOL_KEEP_SWEEP:-600}
  KEEP_ABANDON=${POOL_KEEP_ABANDON:-3600} KEEP_HELD_LEAD=${POOL_KEEP_HELD_LEAD:-2700}
  local value
  for value in "$KEEP_HELD_LEAD" "$KEEP_LEAD" "$KEEP_IDLE" "$KEEP_STUCK" "$KEEP_GRACE" "$KEEP_INTERVAL" "$KEEP_SWEEP" "$KEEP_ABANDON"; do
    [[ $value =~ ^[0-9]+$ ]] || die "POOL_KEEP_* settings are whole seconds"
  done
  [ $((hours * 3600)) -gt "$KEEP_LEAD" ] || die "a $hours h lease is not longer than the ${KEEP_LEAD}s replacement lead"
  KEEP_MAIN=${POOL_KEEP_MAIN_STATE:-$HOME/.ssh/main-owner} KEEP_MAIN_TTL=${POOL_KEEP_MAIN_TTL:-90}
  [[ $KEEP_MAIN_TTL =~ ^[0-9]+$ ]] || die "POOL_KEEP_* settings are whole seconds"
  KEEP_SHARED=${POOL_KEEP_SHARED_OWNER:-$(dirname "$(git -C "$HERE" rev-parse --path-format=absolute --git-common-dir)")}
  cd "$HERE" || die "no $HERE" # gh takes "this repository" from the working directory, wherever keep was started

  exec 6>"$CLAIMS/keep.ctl" 7>>"$CLAIMS/keep.lock"
  flock 6 # target changes and the idle exit never cross
  echo "$count $hours" > "$CLAIMS/keep.target"
  if ! flock -n 7; then
    flock -u 6
    local pid
    pid=$(cat "$CLAIMS/keep.pid" 2>/dev/null || echo unknown)
    pool_keep_log "keep already runs as pid $pid (from $(readlink "/proc/$pid/cwd" || echo '?')): not starting a second one; target set to $count ($hours h) for it"
    return 0
  fi
  echo $$ > "$CLAIMS/keep.pid"
  flock -u 6
  pool_keep_loop
}

# Runs on every exit of the keep shell: an end that keep did not decide itself (a failed command, an unset variable)
# says where it happened.
pool_keep_died() {
  [ -n "${KEEP_ENDED:-}" ] || pool_keep_log "keep died: exit status $1, last failed command: ${KEEP_FAILED:-none seen}"
}

pool_keep_loop() {
  KEEP_ENDED='' KEEP_FAILED=''
  set -E
  trap 'KEEP_FAILED="${BASH_SOURCE[0]##*/}:$LINENO: $BASH_COMMAND"' ERR
  trap 'pool_keep_died $?' EXIT
  local target hours stamp seen now last_held failing='' swept sleeper='' stopping=''
  declare -gA KEEP_DOWN=() KEEP_SAID=() KEEP_REPO=()
  declare -ga KEEP_JOBS=()
  local sig
  for sig in TERM INT HUP; do
    trap "stopping=$sig"'; [ -z "$sleeper" ] || kill "$sleeper" 2>/dev/null || true' "$sig"
  done
  trap '' PIPE
  read -r target hours < "$CLAIMS/keep.target"
  pool_keep_log "keep started: target=$target hours=$hours pid=$$ lead=${KEEP_LEAD}s idle=${KEEP_IDLE}s${POOL_KEEP_SLOTS:+ slots=$POOL_KEEP_SLOTS} supervised=${POOL_KEEP_SUPERVISED:-no} script=$HERE"
  pool_keep_sweep start
  last_held=$(date +%s) swept=$(date +%s)
  while [ -z "$stopping" ]; do
    seen=$(stat -c %y "$CLAIMS/keep.target")
    read -r target hours < "$CLAIMS/keep.target"
    stamp=$(stat -c %Y "$CLAIMS/keep.target") # a new `keep N` means work is going on
    [ "$stamp" -le "$last_held" ] || last_held=$stamp
    if pool_keep_tick "$target" "$hours" 6>&- 7>&-; then # nothing it starts may keep the instance lock
      failing=''
      now=$(date +%s)
      [ "$KEEP_HELD" = 0 ] && [ "${KEEP_FREE:-0}" = 0 ] || last_held=$now
      if [ "$KEEP_HELD" = 0 ] && [ "${KEEP_FREE:-0}" = 0 ] && [ $((now - last_held)) -ge "$KEEP_IDLE" ]; then
        pool_keep_sweep exit # before the lock: a `keep N` meanwhile must not wait for it
        flock 6
        if [ "$(stat -c %y "$CLAIMS/keep.target")" = "$seen" ]; then
          KEEP_ENDED=1
          pool_keep_log "keep exited: no runner had a holder for $(((now - last_held) / 60)) min; they expire on their own"
          rm -f "$CLAIMS/keep.pid"
          exec 7>&-
          flock -u 6
          return 0
        fi
        flock -u 6
        continue
      fi
      if [ $((now - swept)) -ge "$KEEP_SWEEP" ]; then
        swept=$now
        pool_keep_sweep periodic
      fi
    else
      now=$(date +%s)
      : "${failing:=$now}"
      if [ $((now - failing)) -ge 3600 ]; then
        pool_keep_sweep exit
        KEEP_ENDED=1
        pool_keep_log "keep exited: the pool could not be read for an hour"
        rm -f "$CLAIMS/keep.pid"
        return 1
      fi
    fi
    [ -z "$stopping" ] || break
    sleep "$KEEP_INTERVAL" 6>&- 7>&- &
    sleeper=$!
    [ -n "$stopping" ] || wait "$sleeper" || true
    kill "$sleeper" 2>/dev/null || true
    sleeper=''
  done
  pool_keep_sweep exit
  KEEP_ENDED=1
  local rc=0
  if [ "$(cat "$CLAIMS/keep.stop" 2>/dev/null)" = "$$" ]; then pool_keep_log "keep exited: stopped"
  else
    rc=1
    pool_keep_log "keep exited: got SIG$stopping without keep stop"
  fi
  rm -f "$CLAIMS/keep.pid"
  return "$rc"
}
