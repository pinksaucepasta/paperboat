# shellcheck shell=bash
# Blacksmith runners on demand: `<pool>.sh ondemand [HOURS]` and `destroy N`, which `runner take
# --blacksmith linux|macos|windows` and `runner free` call. They are paid by the minute, so keep never has one:
# each is asked for when needed, destroyed when freed, and its job ends by itself after 20 minutes without an SSH session.
#
# Sourced after pool_keep.sh. The caller defines BLACKSMITH_LABEL, ONDEMAND_SLOTS (machine numbers in the order to try
# them), SLOT_RE, ondemand_check (dies if this controller cannot have one) and what pool_keep.sh lists.

# The unfinished jobs of one run of this repository's pool workflow: "NAME|LABELS" each.
run_jobs() {
  pool_bs_gh "$BLACKSMITH_LABEL" api "repos/{owner}/{repo}/actions/runs/$1/jobs?per_page=100" \
    --jq '.jobs[] | select(.status != "completed") | "\(.name)|\(.labels | join(","))"' </dev/null
}

# Cancels each run whose every unfinished job is a Blacksmith job of machine N, which destroys its VM at once. A GitHub
# runner, another slot, or a run that also holds one is never touched. Non-zero: GitHub could not be asked or did not cancel.
destroy() {
  local n=${1:-} ids id jobs line mine other found='' rc=0
  slot "$n"
  cd "$HERE" || die "no $HERE" # gh takes "this repository" from the working directory, wherever the caller is
  ids=$(pool_bs_gh "$BLACKSMITH_LABEL" run list --workflow "$POOL.yml" --limit 100 --json databaseId,status \
    --jq '.[] | select(.status != "completed") | "\(.databaseId)|"' </dev/null) || die "cannot list the runs: $POOL-$n may still be running"
  while IFS='|' read -r id _ <&3; do
    [[ $id =~ ^[0-9]+$ ]] || continue
    jobs=$(run_jobs "$id") || { rc=1; continue; }
    mine='' other=''
    while IFS= read -r line; do
      [ -n "$line" ] || continue
      if [[ ${line%%|*} == "$POOL-$n" && ${line,,} == *'|'*blacksmith* ]]; then mine=1; else other=1; fi
    done <<<"$jobs"
    [ -n "$mine" ] && [ -z "$other" ] || continue
    [ -n "$found" ] || pool_revoke "$n" || echo "$POOL: could not revoke the machine records of $n; sweep retries" >&2
    found=1
    if pool_bs_gh "$BLACKSMITH_LABEL" run cancel "$id" >/dev/null </dev/null; then echo "$POOL-$n: cancelled run $id, its VM ends"
    else rc=1; fi
  done 3<<<"$ids"
  mkdir -p "$CLAIMS"
  [ "$rc" = 0 ] || die "could not make sure $POOL-$n is destroyed: run $POOL.sh destroy $n again (it ends by itself after 20 idle minutes)"
  if [ -n "$found" ]; then
    : > "$CLAIMS/$n.ondemand"
    : > "$CLAIMS/$n"
    touch -d '1 hour ago' "$CLAIMS/$n" # free for the next request at once
  fi
}

# One Blacksmith runner, up within a few minutes at most. $CLAIMS/N.ondemand (its lease end) keeps `runner take POOL`
# and keep off it.
ondemand() {
  local hours=${1:-2} wait=${POOL_ONDEMAND_WAIT:-240} ups claimed jobs n pick='' deadline
  [[ $hours =~ ^[1-3]$ ]] || die "usage: $POOL.sh ondemand [HOURS] (1-3)"
  ondemand_check
  cd "$HERE" || die "no $HERE" # gh takes "this repository" from the working directory, wherever the caller is
  mkdir -p "$CLAIMS"
  exec 9>"$CLAIMS/lock"
  flock -w 600 9 || die "start lock held for >600s" # each request lists the runs under it, and many may be asked for at once
  ups=$(up) || die "cannot see which slots are up: nothing requested"
  declare -ga KEEP_JOBS=()
  if [ "${POOL_ONDEMAND_SCAN:-1}" = 1 ]; then # the scan lists every runner repository's runs (about 30 s under the lock); golden skips it:
    pool_keep_scan # a slot with a job still waiting would later put a second runner on its port
    [ "$KEEP_BAD" = ' ' ] || die "cannot list the runs of every runner repository: nothing requested"
  fi # with POOL_ONDEMAND_SCAN=0 only the claims (15 min) and the slots seen up guard a pick: right while no keep uses these slots
  jobs=$(printf '%s\n' ${KEEP_JOBS[@]+"${KEEP_JOBS[@]}"})
  claimed=$(find "$CLAIMS" -regextype posix-extended -regex ".*/$SLOT_RE" -mmin -15 -printf '%f\n') ||
    die "cannot read the claims: nothing requested"
  for n in $ONDEMAND_SLOTS; do
    if ! grep -qx "$n" <<<"$ups"$'\n'"$claimed" && ! grep -q "^$n|" <<<"$jobs"; then pick=$n; break; fi
  done
  [ -n "$pick" ] || die "no free slot for a Blacksmith runner: $ONDEMAND_SLOTS are all in use (runner board)"
  ssh-keygen -q -R "[127.0.0.1]:$((PORT_BASE + pick))" -f "$KNOWN" >/dev/null 2>&1 || true
  HERE="$HERE" timeout 60 bash -c "$(declare -f pool_bs_gh pool_ref pool_gh pool_off); pool_bs_gh \"\$@\"" _ "$BLACKSMITH_LABEL" \
    workflow run "$POOL.yml" -f slots="$pick" -f hours="$hours" >/dev/null || die "GitHub did not take the workflow dispatch"
  echo "$OWNER" > "$CLAIMS/$pick"
  pool_lease_note "$pick" "$hours"
  echo $(($(date +%s) + hours * 3600)) > "$CLAIMS/$pick.ondemand"
  flock -u 9
  # From here on a paid VM is on its way: leaving without it destroys it. Its job may not be listed for some seconds.
  trap 'destroy "$pick" >&2; exit 130' INT TERM HUP
  pool_revoke "$pick" >&2 || echo "$POOL: could not revoke the previous machine records of $pick; sweep retries" >&2
  echo "$POOL: waiting for SSH on the Blacksmith runner $POOL-$pick…" >&2
  deadline=$((SECONDS + wait))
  until answers "$pick"; do
    if [ $SECONDS -ge $deadline ]; then
      (destroy "$pick") >&2 || true
      die "$POOL-$pick did not answer within $wait s and was cancelled: gh run list --workflow $POOL.yml"
    fi
    sleep 5
  done
  trap - INT TERM HUP
  echo "$POOL-$pick"
}
