#!/bin/sh
# paperboat-backup: pgBackRest backups of a Paperboat database, on the database host as root. pbh runs it on a self-hosted machine;
# on our own cloud it is run by hand (deploy/pgbackrest/README.md).
#   paperboat-backup setup < ENV_FILE    install pgBackRest, its config, WAL archiving, the cron schedule and the stanza
#   paperboat-backup configure < ENV_FILE  only the config, to read a repository before a restore on a new machine
#   paperboat-backup backup full|diff|auto  one backup in every repository (auto: full when the newest full is a week old, else diff)
#   paperboat-backup verify              every backup and WAL file in the repository is readable and intact (cron: Wednesday)
#   paperboat-backup restore-test [TIME] restore into a scratch copy, start and check it, delete it (cron: the 1st of the month)
#   paperboat-backup restore TIME|latest replace the live database with TIME ('YYYY-MM-DD HH:MM:SS', UTC), then the issuer epoch
#   paperboat-backup restore-empty|restore-back TIME|latest  the same in two steps: into a cluster that must be empty, or over the
#     live one. What was there is kept beside it until restore-accept (go on with the restored one) or restore-undo (return to it)
#   paperboat-backup info | locked       what the repositories hold (JSON) | the installation's locked keys and settings (base64)
# The schedule is the pgBackRest user guide's ("Schedule a Backup": cron, weekly full, daily diff), restores its PITR example.
set -eu
conf=/etc/pgbackrest/pgbackrest.conf stanza=paperboat self=/usr/local/sbin/paperboat-backup
say() { echo "$(date -u +%FT%TZ) paperboat-backup: $*"; }
die() { say "$*" >&2; exit 1; }
# pgbr TIMEOUT ARGS...; idle (backup, verify, restore-test) runs at low CPU and IO priority, as the old systemd units did
# --foreground keeps it in this process group, so that stopping pbh stops it too.
# shellcheck disable=SC2086 # idle is a word list
pgbr() { t=$1; shift; timeout --foreground "$t" ${idle:-} runuser -u postgres -- pgbackrest --stanza=$stanza "$@"; }
time_ok() {
  case $1 in [0-9][0-9][0-9][0-9]-[0-1][0-9]-[0-3][0-9]\ [0-2][0-9]:[0-5][0-9]:[0-5][0-9]) ;; *) return 1 ;; esac
  date -u -d "$1" >/dev/null 2>&1  # a real date and time, checked before anything stops
}
[ "$(id -u)" = 0 ] || die "run as root on the database host"
cluster() {  # the Debian cluster pgBackRest backs up, from the config setup wrote
  live=$(sed -n 's/^pg1-path=//p' "$conf" 2>/dev/null) || true
  [ -n "$live" ] || die "no $conf: run paperboat-backup setup first"
  PGPORT=$(sed -n 's/^pg1-port=//p' "$conf") && export PGPORT
  name=$(basename "$live") version=$(basename "$(dirname "$live")")
  bin=/usr/lib/postgresql/$version/bin
  repos=$(sed -n 's/^repo\([12]\)-path=.*/\1/p' "$conf" | sort -u)
}
sql() { timeout 300 runuser -u postgres -- psql -X -Atq -v ON_ERROR_STOP=1 "$@"; }
q_check="select (select count(*) from information_schema.tables where table_schema = 'paperboat')
  || ' tables, migration ' || (select max(version_id) from paperboat.goose_db_version where is_applied)
  || ', ' || (select count(*) from paperboat.users) || ' users'"

configure() {
  # ENV_FILE (outside the checkout, mode 600): KEY=VALUE lines, read here and never sourced. repoN- lines are pgBackRest's own options
  # for where repository N is; how it is encrypted and how long it keeps backups is decided here.
  PG_CLUSTER=main SCHEDULE='0 1 * * *' KEEP_DAYS=28 ANY_SECOND=true QUEUE_MAX='' RUNNER=paperboat-backup PG_VERSION='' PASSPHRASE='' places=''
  # shellcheck disable=SC2034 # v is read by the eval
  while IFS='=' read -r k v; do
    case $k in
      PG_VERSION | PG_CLUSTER | PASSPHRASE | SCHEDULE | KEEP_DAYS | ANY_SECOND | QUEUE_MAX | RUNNER) eval "$k=\$v" ;;
      repo[12]-cipher-* | repo[12]-retention-*) die "setup: $k is decided by this script" ;;
      repo[12]-*) places="$places$k=$v
" ;;
      '' | \#*) ;;
      *) die "setup: unknown key '$k'" ;;
    esac
  done
  for k in PG_VERSION PASSPHRASE places; do
    eval "[ -n \"\${$k:-}\" ]" || die "setup: PG_VERSION, PASSPHRASE and the repo1- lines are required on stdin ($k is not set)"
  done
  row=$(pg_lsclusters -h | awk -v v="$PG_VERSION" -v c="$PG_CLUSTER" '$1 == v && $2 == c { print $3, $6 }')
  [ -n "$row" ] || die "setup: there is no PostgreSQL cluster $PG_VERSION/$PG_CLUSTER"
  { command -v pgbackrest && command -v cron; } >/dev/null ||
    DEBIAN_FRONTEND=noninteractive apt-get install -y -q pgbackrest cron >/dev/null  # cron runs the schedule
  cmp -s "$0" "$self" || install -m 755 "$0" "$self"
  install -d -o root -g postgres -m 750 /etc/pgbackrest
  install -d -o postgres -g postgres -m 750 /var/spool/pgbackrest /var/log/pgbackrest /var/lib/pgbackrest
  [ ! -f /etc/pgbackrest.conf ] || mv /etc/pgbackrest.conf /etc/pgbackrest.conf.pkgdefault  # it would shadow ours
  (
    umask 027
    {
      echo '[global]'
      printf %s "$places"
      # A weekly full and all WAL since the oldest one kept: any second of the last KEEP_DAYS days.
      printf %s "$places" | sed -n 's/^repo\([12]\)-.*/\1/p' | sort -u | while read -r n; do
        printf 'repo%s-%s\n' "$n" "retention-full-type=time" "$n" "retention-full=$KEEP_DAYS" \
          "$n" "cipher-type=aes-256-cbc" "$n" "cipher-pass=$PASSPHRASE"
      done
      [ -z "$QUEUE_MAX" ] || echo "archive-push-queue-max=$QUEUE_MAX"
      cat <<EOF
compress-type=zst
process-max=2
archive-async=y
spool-path=/var/spool/pgbackrest
log-level-console=info
log-level-file=info
start-fast=y

[$stanza]
pg1-path=${row#* }
pg1-port=${row%% *}
EOF
    } > "$conf.new"
  )
  chown root:postgres "$conf.new" && mv "$conf.new" "$conf"
  cluster
}

setup() {
  configure
  no_pending_restore
  log=/var/log/pgbackrest/paperboat-backup.log
  if [ "$ANY_SECOND" = true ]; then timeout_s=60; else timeout_s=0; fi
  sql -c "alter system set archive_mode = on" -c "alter system set archive_timeout = $timeout_s" \
    -c "alter system set archive_command = 'pgbackrest --stanza=$stanza archive-push %p'"
  sql -c "select pg_reload_conf()" >/dev/null
  [ "$(sql -c 'show archive_mode')" = on ] || {
    say "setup: archive_mode needs a Postgres restart: pg_ctlcluster $PG_VERSION $PG_CLUSTER restart, then run setup again" >&2
    exit 3
  }
  pgbr 300 stanza-create  # refuses a repository that holds another database's backups
  pgbr 600 check
  {
    cat <<EOF
# paperboat-backup setup; the host time zone (UTC on our hosts). Output in $log.
PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
$SCHEDULE root $RUNNER backup auto >> $log 2>&1
0 4 * * 3 root $RUNNER verify >> $log 2>&1
0 5 1 * * root $RUNNER restore-test >> $log 2>&1
EOF
    [ "$RUNNER" = paperboat-backup ] || echo "*/5 * * * * root $RUNNER check >> $log 2>&1"
  } > /etc/cron.d/.paperboat-backup.new  # cron passes over a name with a dot
  chmod 644 /etc/cron.d/.paperboat-backup.new && mv /etc/cron.d/.paperboat-backup.new /etc/cron.d/paperboat-backup
  say "setup done. First full backup now: paperboat-backup backup full"
}

# What a person sees in the list of backups before a restore, noted on each backup: a restore must not start on another kind of
# processor (the files are not portable) and installs the RELEASE that wrote it.
notes() {
  set -- "arch=$(dpkg --print-architecture)" "release=${RELEASE:-}" \
    "users=$(sql -d paperboat -c 'select count(*) from paperboat.users' 2>/dev/null)" \
    "computers=$(sql -d paperboat -c 'select count(*) from paperboat.user_machines where deleted_at is null and revoked_at is null' 2>/dev/null)"
  for note in "$@"; do
    case $note in *=) ;; *[!A-Za-z0-9=._+-]*) ;; *) echo "--annotation=$note" ;; esac
  done
}

backup() {  # full|diff|auto: each repository on its own, so that one that is away does not stop the other
  cluster
  no_pending_restore
  annotations=$(notes) failed=''
  for repo in $repos; do
    type=$1
    if [ "$type" = auto ]; then
      # A label starts with its date: 20261220-010003F.
      newest=$(pgbr 300 --repo="$repo" info | sed -n 's/^ *full backup: \([0-9]\{8\}\)-.*/\1/p' | tail -n 1)
      if [ -n "$newest" ] && [ "$newest" -gt "$(date -d '7 days ago' +%Y%m%d)" ]; then type='diff'; else type=full; fi
    fi
    # shellcheck disable=SC2086 # one word per note
    if pgbr 6h --repo="$repo" --type="$type" $annotations backup; then
      say "backup $type to repository $repo done"
    else
      failed="$failed $repo"
    fi
  done
  [ -z "$failed" ] || die "backup: failed for repository$failed"
  # What a restore replaced is kept for a week, and until the restored database has a backup of its own.
  find "$(dirname "$live")" -mindepth 1 -maxdepth 1 -type d -name "$name.replaced-*" -mtime +7 -exec rm -rf {} +
}

restore_test() {  # TIME: restore it and print what it holds; none: restore to now and compare with the live database
  cluster
  no_pending_restore
  etc=/etc/postgresql/$version/$name dir=/var/lib/postgresql/restoretest port=5499 at=${1:-}
  exec 9> /var/lib/postgresql/restoretest.lock
  flock -n 9 || die "restore-test: another restore test is running"
  scrub() {  # a run killed before its cleanup leaves the copy (and maybe its server) behind
    [ ! -f "$dir/postmaster.pid" ] || runuser -u postgres -- "$bin/pg_ctl" -D "$dir" stop -m immediate >/dev/null 2>&1 || true
    rm -rf "$dir"
  }
  cleanup() {
    rc=$?; trap - EXIT; set +e
    [ "$rc" = 0 ] || [ ! -f "$dir/server.log" ] || tail -n 30 "$dir/server.log" >&2
    scrub; exit "$rc"
  }
  trap cleanup EXIT
  trap 'exit 143' HUP INT TERM
  scrub
  # The live database keeps room to grow: the copy may use free space only above max(4 GiB, 15% of the disk).
  need=$(du -sk "$live" | cut -f1) disk=$(df -Pk /var/lib/postgresql | awk 'NR == 2 { print $2, $4 }')
  total=${disk% *} free=${disk#* }
  reserve=$(( total * 15 / 100 > 4194304 ? total * 15 / 100 : 4194304 ))
  [ "$free" -gt $(( need + reserve )) ] ||
    die "restore-test: not enough disk: $((free >> 20)) GiB free, needs $(((need + reserve) >> 20)) GiB"
  if [ -z "$at" ]; then
    expect=$(sql -d paperboat -c "$q_check")
    target=$(sql -d paperboat -c "select to_char(clock_timestamp() at time zone 'UTC', 'YYYY-MM-DD HH24:MI:SS.US')")
  else
    target=$at
  fi
  sql -d paperboat -c 'select pg_current_xact_id()' >/dev/null  # a commit after the target: replay stops at it
  pgbr 600 check  # switches WAL and waits until the target is in the repository
  say "restore-test: restoring $target UTC into $dir"
  install -d -o postgres -g postgres -m 700 "$dir"
  # The repository passphrase and SFTP key stay in this host's config: nothing leaves the database host.
  pgbr 4h --pg1-path="$dir" --type=time --target="$target+00" \
    --target-action=promote --archive-mode=off restore
  runuser -u postgres -- touch "$dir/postgresql.conf"  # Debian keeps the configuration in /etc
  # Socket-only on its own port, archiving off; hot_standby=off: no connections before the promote.
  timeout 4h runuser -u postgres -- "$bin/pg_ctl" -D "$dir" -l "$dir/server.log" -w -t 14000 -o "-p $port \
    -c listen_addresses='' -c unix_socket_directories=$dir -c archive_mode=off -c hot_standby=off \
    -c hba_file=$etc/pg_hba.conf -c ident_file=$etc/pg_ident.conf" start 9>&-
  promoted "$dir" -h "$dir" -p "$port"
  got=$(sql -h "$dir" -p "$port" -d paperboat -c "$q_check")
  say "restore-test: $target UTC holds $got"
  issuer_epoch | sql -h "$dir" -p "$port" -d paperboat >/dev/null  # the step a real restore runs applies to this schema
  [ -z "$at" ] || return 0
  # Rows committed between the live count and the target may differ; a lost backup chain differs by far more.
  [ "${got%,*}" = "${expect%,*}" ] || die "restore-test: restored $got, live has $expect"
  u=${got##*, } u=${u% users} l=${expect##*, } l=${l% users}
  [ "$l" -gt 0 ] || die "restore-test: the live database has no users"
  [ $(( u > l ? u - l : l - u )) -le $(( l / 100 + 10 )) ] || die "restore-test: restored $got, live has $expect"
  say "restore-test: PASS (tables, migration and users match the live database)"
}

promoted() {  # DATADIR [psql args]: wait until the restored server has replayed to the target and promoted
  d=$1; shift
  deadline=$(( $(date +%s) + 14400 ))
  until [ "$(sql "$@" -d paperboat -c 'select pg_is_in_recovery()' 2>/dev/null)" = f ]; do
    runuser -u postgres -- "$bin/pg_ctl" -D "$d" status >/dev/null || die "the restored server stopped in recovery"
    [ "$(date +%s)" -lt "$deadline" ] || die "not promoted after 4 h of replay"
    sleep 5
  done
}

no_pending_restore() {
  [ ! -e "$live.before-restore" ] || die "a restore is not finished: restore-accept to go on with the restored database, or restore-undo to return to the one before"
}

# The lock is not passed on to Postgres, which would hold it as long as it runs.
one_restore() { exec 8> /run/lock/paperboat-restore.lock; flock -n 8 || die "restore: another restore is running"; }
pg_cluster() { pg_ctlcluster "$version" "$name" "$@" 8>&-; }

running() { runuser -u postgres -- "$bin/pg_ctl" -D "$live" status >/dev/null 2>&1; }

no_clients() {
  n=$(sql -d postgres -c "select count(*) from pg_stat_activity where backend_type = 'client backend' and pid <> pg_backend_pid()")
  [ "$n" = 0 ] || die "restore: $n other connections to the database: stop every server first (deploy/pgbackrest/README.md 'Restore')"
}

# must_be_empty: a restore on a new machine never replaces data. Anything that cannot be looked at counts as data.
must_be_empty() {
  running || pg_cluster start || die "restore: cannot look into the database that is here, so it is not replaced"
  no_clients
  databases=$(sql -d postgres -c "select datname from pg_database where datname <> 'template0' order by 1") || die "restore: cannot list the databases here"
  for database in $databases; do
    case $database in postgres | template1 | paperboat) ;; *) die "restore: this machine has a database '$database'. Restore onto an empty one" ;; esac
    n=$(sql -d "$database" -c "select count(*) from pg_class c join pg_namespace n on n.oid = c.relnamespace
      where n.nspname !~ '^pg_' and n.nspname <> 'information_schema'") || die "restore: cannot look into the database '$database'"
    [ "$n" = 0 ] || die "restore: the database here is not empty ($n objects in '$database'). Nothing was changed. Restore onto an empty machine"
  done
}

restore_begin() {  # empty|back TIME|latest
  cluster
  one_restore
  no_pending_restore
  if [ "$2" = latest ]; then target=; else target=$2; fi
  ! mountpoint -q "$live" || die "restore: $live is a mount point, so the database there cannot be kept aside. Mount the disk one folder higher"
  if [ "$1" = empty ]; then
    must_be_empty
  else
    # The present state stays on the disk, so there must be room for both.
    need=$(du -skL "$live" | cut -f1) free=$(df -Pk "$live" | awk 'NR == 2 { print $4 }')
    [ "$free" -gt $(( need + need / 10 + 1048576 )) ] ||
      die "restore: not enough disk to keep the present database beside the restored one: $((free >> 20)) GiB free, needs $(( (need + need / 10 + 1048576) >> 20 )) GiB"
    if running; then
      no_clients
      sql -d paperboat -c 'select pg_current_xact_id()' >/dev/null  # a commit after the target: replay stops at it
      pgbr 600 check || die "restore: the live WAL is not all archived (pgbackrest check above); fix it, or stop Postgres to restore without it"
    fi
  fi
  # Up to the move a failure or a signal only starts Postgres again: nothing may be deleted before the database is kept aside. What
  # counts is where the database is, not what mv answered: a signal can end mv after its rename.
  stop=''
  trap 'stop=1' HUP INT TERM
  ! running || pg_cluster stop || true
  if [ -z "$stop" ] && ! running; then mv -T "$live" "$live.before-restore" || true; fi
  if ! kept_aside; then
    running || pg_cluster start || true
    die "restore: the database that is here could not be moved aside. Nothing was changed"
  fi
  trap restore_failed EXIT
  trap 'exit 143' HUP INT TERM
  [ -z "$stop" ] || exit 143
  if [ "$1" = empty ]; then touch "$live.before-restore/paperboat-was-empty"; else rm -f "$live.before-restore/paperboat-was-empty"; fi
  install -d -o postgres -g postgres -m 700 "$live"
  say "restore: restoring ${target:-the newest archived state}${target:+ UTC} into $live"
  if [ -n "$target" ]; then set -- --type=time "--target=$target+00" --target-action=promote; else set --; fi
  # Archiving stays off until restore-accept: a restored database that is given up must not leave a newer timeline in the repository,
  # which every later restore would follow instead of the real one.
  pgbr 4h ${REPO:+--repo="$REPO"} "$@" --archive-mode=off restore
  # Off during the replay: with it on, Postgres refuses settings lower than those of the machine that made the backup.
  echo "hot_standby = 'off'" >> "$live/postgresql.auto.conf"
  pg_cluster start || true  # a long replay outlasts its wait; promoted below watches it to the end
  promoted "$live"
  issuer_epoch | sql -d paperboat
  trap - EXIT HUP INT TERM
  say "restore: restored $(sql -d paperboat -c "$q_check")"
}

restore_failed() {
  rc=$?; trap - EXIT; set +e
  tail -n 30 "/var/log/postgresql/postgresql-$version-$name.log" >&2
  say "restore: failed; returning to the database that was here" >&2
  put_back
  exit "$(( rc == 0 ? 1 : rc ))"
}

# kept_aside: the database from before the restore is beside the live folder, whole (a rename moves all of it or nothing).
kept_aside() { [ -s "$live.before-restore/PG_VERSION" ] && [ -s "$live.before-restore/global/pg_control" ]; }

# put_back: the restored copy goes. It is in the repository, and nothing was written to it that anyone was told is kept. It is deleted
# last, after the database from before is in its place; run again after any interruption, it goes on where it stopped.
put_back() {
  kept_aside || die "restore: there is no complete database in $live.before-restore. Nothing was deleted"
  ! running || pg_cluster stop -m immediate || runuser -u postgres -- "$bin/pg_ctl" -D "$live" stop -m immediate
  ! running || die "restore: the restored database does not stop; the one before is untouched in $live.before-restore"
  if [ -e "$live" ]; then
    rm -rf "$live.given-up"
    mv -T "$live" "$live.given-up" || die "restore: cannot move the restored database away; the one before is untouched in $live.before-restore"
  fi
  mv -T "$live.before-restore" "$live" || die "restore: cannot move the database back; it is untouched in $live.before-restore"
  rm -f "$live/paperboat-was-empty"
  rm -rf "$live.given-up"
  pg_cluster start
}

restore_undo() {
  cluster
  one_restore
  [ -d "$live.before-restore" ] || die "restore-undo: there is no unfinished restore"
  put_back
  say "restore-undo: the database from before the restore is back"
}

restore_accept() {
  cluster
  one_restore
  [ -d "$live.before-restore" ] || die "restore-accept: there is no unfinished restore"
  [ "$(sql -d paperboat -c 'select pg_is_in_recovery()')" = f ] || die "restore-accept: the restored database is not ready"
  # From here there is no undo: once the restored database archives, its timeline is in the repository.
  kept=$live.replaced-$(date -u +%Y%m%dT%H%M%SZ)
  touch "$live.before-restore" && mv -T "$live.before-restore" "$kept"
  sql -c "alter system set archive_mode = on" -c "alter system reset hot_standby"
  pg_cluster restart
  # Written while archiving was off, so Postgres does not send it: without it, no restore finds the way from an older backup to this timeline.
  history=$(find "$live/pg_wal" -maxdepth 1 -name '*.history' | sort | tail -n 1)
  [ -z "$history" ] || pgbr 300 --no-archive-async archive-push "$history"
  pgbr 600 check
  if [ -e "$kept/paperboat-was-empty" ]; then
    rm -rf "$kept"
  else
    say "restore-accept: the database from before is kept for a week in $kept"
  fi
  say "restore-accept: done. Take a full backup now: paperboat-backup backup full"
}

# The issuer epoch (PLAN 3b "Offline-capable authority" point 7), run after every restore before a server starts. A
# restore rolls back the counters that clients hold and compare monotonically: a daemon that saw a later generation
# refused every new configuration as stale (cli tailnet/authority.go Apply), a relay fenced every new grant, a host
# refused every new managed-SSH CA set and was woken for no topic change, until the restored counter climbed past what
# they held (NetBird's network serial has the same wedge: ref/netbird/client/internal/engine.go updateNetworkMap
# "received outdated NetworkMap"). Each such counter is (issuer_epoch, generation) in one integer: the epoch is the high
# bits, seconds since 2026-01-01 UTC times 2^20 (2^53 is 272 years away). Lifting every counter to the current epoch puts
# it above anything issued before the restore, so clients take the restored state as newer and nothing issued after the
# restore point is issued again under the same number. Time, not epoch+1, so a second restore to a point before the
# first still lands above the first. Plain SQL, not a migration, so it runs on the schema the restore brought back.
# Updating only these columns fires no publishing trigger. TestRestoreRaisesIssuerEpochOnPostgres runs this heredoc.
issuer_epoch() {
  cat <<'ISSUER_EPOCH'
DO $$
DECLARE
 base bigint := floor(extract(epoch FROM clock_timestamp() - timestamptz '2026-01-01 00:00:00+00'))::bigint * 1048576;
BEGIN
 -- Peer-network configurations, relay grants and regional candidates all carry this generation.
 UPDATE paperboat.peer_network_identities SET config_generation = GREATEST(config_generation + 1, base);
 UPDATE paperboat.machine_topic_generations SET generation = GREATEST(generation + 1, base);
 -- account_topic_generations is a view: base row + bumps (migration 450), so the base carries the epoch.
 UPDATE paperboat.account_topic_base SET generation = GREATEST(generation + 1, base);
 IF EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema = 'paperboat'
   AND table_name = 'managed_ssh_ca_fetches' AND column_name = 'set_version') THEN  -- migration 564
  UPDATE paperboat.managed_ssh_ca_fetches SET set_version = GREATEST(set_version + 1, base);
 END IF;
 -- Endpoints registered after the restore point lost their rows; their addresses are not handed to new endpoints.
 PERFORM setval('paperboat.peer_network_virtual_address_seq',
  GREATEST((SELECT last_value FROM paperboat.peer_network_virtual_address_seq), base));
 RAISE NOTICE 'issuer epoch raised to %', base;
END $$;
ISSUER_EPOCH
}

case ${1:-}:$# in
  backup:2 | verify:1 | restore-test:*) idle="nice -n 10 ionice -c 3" ;;
esac
case ${1:-}:$# in
  setup:1) setup ;;
  configure:1) configure ;;
  backup:2) case $2 in full | diff | auto) backup "$2" ;; *) die "backup full|diff|auto" ;; esac ;;
  verify:1) cluster; for repo in $repos; do pgbr 6h --repo="$repo" verify; done; say "verify done" ;;
  restore-test:1) restore_test ;;
  restore-test:2) time_ok "$2" || die "restore-test ['YYYY-MM-DD HH:MM:SS' UTC]"; restore_test "$2" ;;
  restore:2 | restore-empty:2 | restore-back:2)
    [ "$2" = latest ] || time_ok "$2" || die "$1 'YYYY-MM-DD HH:MM:SS' (UTC) | latest"
    case $1 in
      restore-empty) restore_begin empty "$2" ;;
      restore-back) restore_begin back "$2" ;;
      restore) restore_begin back "$2"; restore_accept; say "restore: start the server whose schema that is" ;;
    esac ;;
  restore-accept:1) restore_accept ;;
  restore-undo:1) restore_undo ;;
  info:1) cluster; pgbr 120 --log-level-console=error info --output=json ;;
  locked:1) cluster; sql -d paperboat -c "select translate(encode(locked, 'base64'), E'\n', '') from paperboat.installation_recovery" ;;
  *) sed -n '2,15p' "$0" >&2; exit 2 ;;
esac
