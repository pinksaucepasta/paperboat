#!/bin/sh
# paperboat-backup: pgBackRest backups of the production database, run by hand on the database host as root (README.md).
#   paperboat-backup setup < ENV_FILE    install pgBackRest, its config, WAL archiving, the cron schedule and the stanza
#   paperboat-backup backup full|diff    one backup (cron: full on Sunday, diff Monday to Saturday, 01:00)
#   paperboat-backup verify              every backup and WAL file in the repository is readable and intact (cron: Wednesday)
#   paperboat-backup restore-test [TIME] restore into a scratch copy, start and check it, delete it (cron: the 1st of the month)
#   paperboat-backup restore TIME|latest replace the live database with TIME ('YYYY-MM-DD HH:MM:SS', UTC), then the issuer epoch
# The schedule is the pgBackRest user guide's ("Schedule a Backup": cron, weekly full, daily diff), restores its PITR example.
set -eu
conf=/etc/pgbackrest/pgbackrest.conf stanza=paperboat self=/usr/local/sbin/paperboat-backup
say() { echo "$(date -u +%FT%TZ) paperboat-backup: $*"; }
die() { say "$*" >&2; exit 1; }
# pgbr TIMEOUT ARGS...; idle (backup, verify, restore-test) runs at low CPU and IO priority, as the old systemd units did
# shellcheck disable=SC2086 # idle is a word list
pgbr() { t=$1; shift; timeout "$t" ${idle:-} runuser -u postgres -- pgbackrest --stanza=$stanza "$@"; }
time_ok() {
  case $1 in [0-9][0-9][0-9][0-9]-[0-1][0-9]-[0-3][0-9]\ [0-2][0-9]:[0-5][0-9]:[0-5][0-9]) ;; *) return 1 ;; esac
  date -u -d "$1" >/dev/null 2>&1  # a real date and time, checked before anything stops
}
[ "$(id -u)" = 0 ] || die "run as root on the database host"
cluster() {  # the Debian cluster pgBackRest backs up, from the config setup wrote
  live=$(sed -n 's/^pg1-path=//p' "$conf" 2>/dev/null) || true
  [ -n "$live" ] || die "no $conf: run paperboat-backup setup first"
  version=$(basename "$(dirname "$live")")
  bin=/usr/lib/postgresql/$version/bin
}
sql() { timeout 300 runuser -u postgres -- psql -X -Atq -v ON_ERROR_STOP=1 "$@"; }
q_check="select (select count(*) from information_schema.tables where table_schema = 'paperboat')
  || ' tables, migration ' || (select max(version_id) from paperboat.goose_db_version where is_applied)
  || ', ' || (select count(*) from paperboat.users) || ' users'"

setup() {
  # ENV_FILE (outside the checkout, mode 600): KEY=VALUE lines, read here and never sourced.
  # shellcheck disable=SC2034 # v is read by the eval
  while IFS='=' read -r k v; do
    case $k in
      PG_VERSION | REPO_HOST | REPO_PORT | REPO_USER | REPO_PATH | PASSPHRASE) eval "$k=\$v" ;;
      '' | \#*) ;;
      *) die "setup: unknown key '$k' (PG_VERSION REPO_HOST REPO_PORT REPO_USER REPO_PATH PASSPHRASE)" ;;
    esac
  done
  for k in PG_VERSION REPO_HOST REPO_PORT REPO_USER REPO_PATH PASSPHRASE; do
    eval "[ -n \"\${$k:-}\" ]" || die "setup: $k is not set on stdin"
  done
  key=/var/lib/postgresql/.ssh/storagebox_ed25519
  for f in "$key" /var/lib/postgresql/.ssh/known_hosts; do
    [ -s "$f" ] || die "setup: postgres needs the repository SFTP key $key and the repository host key in its known_hosts"
  done
  DEBIAN_FRONTEND=noninteractive apt-get install -y -q pgbackrest cron >/dev/null  # cron runs the schedule
  cmp -s "$0" "$self" || install -m 755 "$0" "$self"
  install -d -o root -g postgres -m 750 /etc/pgbackrest
  install -d -o postgres -g postgres -m 750 /var/spool/pgbackrest /var/log/pgbackrest /var/lib/pgbackrest
  [ ! -f /etc/pgbackrest.conf ] || mv /etc/pgbackrest.conf /etc/pgbackrest.conf.pkgdefault  # it would shadow ours
  (umask 027; cat > "$conf.new") <<EOF
[global]
repo1-type=sftp
repo1-sftp-host=$REPO_HOST
repo1-sftp-host-port=$REPO_PORT
repo1-sftp-host-user=$REPO_USER
repo1-sftp-private-key-file=$key
repo1-sftp-host-key-check-type=strict
repo1-sftp-known-host=/var/lib/postgresql/.ssh/known_hosts
repo1-sftp-host-key-hash-type=sha256
# The sub-account home inside its SFTP chroot; its parent is not writable.
repo1-path=$REPO_PATH
# 4 weekly fulls: point-in-time restore to any second of the last ~4 weeks.
repo1-retention-full=4
repo1-cipher-type=aes-256-cbc
repo1-cipher-pass=$PASSPHRASE
compress-type=zst
process-max=2
archive-async=y
spool-path=/var/spool/pgbackrest
log-level-console=info
log-level-file=info
start-fast=y

[$stanza]
pg1-path=/var/lib/postgresql/$PG_VERSION/main
pg1-port=5432
EOF
  chown root:postgres "$conf.new" && mv "$conf.new" "$conf"
  log=/var/log/pgbackrest/paperboat-backup.log
  cat > /etc/cron.d/paperboat-backup <<EOF
# helper/internal/database/backup.sh setup; the host time zone (UTC on our hosts). Output in $log.
PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
0 1 * * 0   root paperboat-backup backup full >> $log 2>&1
0 1 * * 1-6 root paperboat-backup backup diff >> $log 2>&1
0 4 * * 3   root paperboat-backup verify >> $log 2>&1
0 5 1 * *   root paperboat-backup restore-test >> $log 2>&1
EOF
  # All WAL is archived and kept for four weeks. Most of it is whole pages, copied at their first change after a checkpoint.
  sql -c "alter system set archive_mode = on" -c "alter system set archive_timeout = 60" \
    -c "alter system set wal_compression = zstd" -c "alter system set checkpoint_timeout = '15min'" \
    -c "alter system set archive_command = 'pgbackrest --stanza=$stanza archive-push %p'"
  sql -c "select pg_reload_conf()" >/dev/null
  [ "$(sql -c 'show archive_mode')" = on ] ||
    die "setup: archive_mode needs a Postgres restart: pg_ctlcluster $PG_VERSION main restart, then run setup again"
  pgbr 300 stanza-create
  pgbr 600 check
  say "setup done. First full backup now: paperboat-backup backup full"
}

restore_test() {  # TIME: restore it and print what it holds; none: restore to now and compare with the live database
  cluster
  etc=/etc/postgresql/$version/main dir=/var/lib/postgresql/restoretest port=5499 at=${1:-}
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

restore() {  # TIME|latest: replace the live cluster (pgBackRest user guide "Point-in-Time Recovery", --delta)
  cluster
  if [ "$1" = latest ]; then target=; else target=$1; fi
  if runuser -u postgres -- "$bin/pg_ctl" -D "$live" status >/dev/null 2>&1; then
    n=$(sql -d paperboat -c "select count(*) from pg_stat_activity where backend_type = 'client backend'
      and pid <> pg_backend_pid()")
    [ "$n" = 0 ] || die "restore: $n other connections to the database: stop every server first (README.md 'Restore')"
    sql -d paperboat -c 'select pg_current_xact_id()' >/dev/null  # a commit after the target: replay stops at it
    pgbr 600 check || die "restore: the live WAL is not all archived (pgbackrest check above); fix it, or stop Postgres to restore without it"
    pg_ctlcluster "$version" main stop
  fi
  say "restore: restoring ${target:-the newest archived state}${target:+ UTC} into $live"
  if [ -n "$target" ]; then set -- --type=time "--target=$target+00" --target-action=promote; else set --; fi
  pgbr 4h --delta "$@" restore
  pg_ctlcluster "$version" main start || true  # a long replay outlasts its wait; promoted below watches it to the end
  promoted "$live"
  issuer_epoch | sql -d paperboat
  say "restore: done: $(sql -d paperboat -c "$q_check"). Start the server whose schema that is; then: paperboat-backup backup full"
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
  backup:2) case $2 in full | diff) pgbr 6h --type="$2" backup && say "backup $2 done" ;; *) die "backup full|diff" ;; esac ;;
  verify:1) pgbr 6h verify && say "verify done" ;;
  restore-test:1) restore_test ;;
  restore-test:2) time_ok "$2" || die "restore-test ['YYYY-MM-DD HH:MM:SS' UTC]"; restore_test "$2" ;;
  restore:2) [ "$2" = latest ] || time_ok "$2" || die "restore 'YYYY-MM-DD HH:MM:SS' (UTC) | latest"; restore "$2" ;;
  *) sed -n '2,7p' "$0" >&2; exit 2 ;;
esac
