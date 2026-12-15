#!/bin/sh
# Proves a pgBackRest point-in-time restore from the off-site repository, on the database host, as postgres
# (paperboat-restore-test.service monthly; by hand: systemctl start paperboat-restore-test, or see README.md "Restore").
#   paperboat-restore-test           restore to now, compare with the live database
#   paperboat-restore-test TIME      restore to TIME ('YYYY-MM-DD HH:MM:SS', UTC) and print what it holds (no live comparison)
# Restores into a scratch directory, starts it socket-only on its own port with archiving off, checks it, stops it and
# deletes it on every exit. The repository passphrase and SFTP key stay where they are: nothing leaves this host.
set -eu
[ "$(id -un)" = postgres ] || { echo "restore-test: run as postgres (systemctl start paperboat-restore-test)" >&2; exit 2; }
case $#:${1:-} in
  0: | 1:[0-9][0-9][0-9][0-9]-[0-1][0-9]-[0-3][0-9]\ [0-2][0-9]:[0-5][0-9]:[0-5][0-9]) ;;
  *) echo "usage: $0 ['YYYY-MM-DD HH:MM:SS' in UTC]" >&2; exit 2 ;;
esac
version=${PG_VERSION:-17}
bin=/usr/lib/postgresql/$version/bin etc=/etc/postgresql/$version/main live=/var/lib/postgresql/$version/main
dir=/var/lib/postgresql/restoretest port=5499 at=${1:-}
exec 9> /var/lib/postgresql/restoretest.lock
flock -n 9 || { echo "restore-test: another restore test is running" >&2; exit 1; }

scrub() {  # a run killed before its cleanup leaves the directory (and maybe its server) behind
  [ ! -f "$dir/postmaster.pid" ] || "$bin/pg_ctl" -D "$dir" stop -m immediate >/dev/null 2>&1 || true
  rm -rf "$dir"
}
cleanup() {
  rc=$?; trap - EXIT; set +e
  [ "$rc" = 0 ] || [ ! -f "$dir/server.log" ] || tail -n 30 "$dir/server.log" >&2
  scrub
  exit "$rc"
}
trap cleanup EXIT
trap 'exit 143' HUP INT TERM
cd /
scrub

# The live database must keep room to grow: the restore may use free space only above max(4 GiB, 15% of the disk).
need=$(du -sk "$live" | cut -f1)
disk=$(df -Pk /var/lib/postgresql | awk 'NR == 2 { print $2, $4 }')
total=${disk% *} free=${disk#* }
reserve=$(( total * 15 / 100 > 4194304 ? total * 15 / 100 : 4194304 ))
[ "$free" -gt $(( need + reserve )) ] ||
  { echo "restore-test: not enough disk: $((free >> 20)) GiB free, needs $(((need + reserve) >> 20)) GiB" >&2; exit 1; }

live_sql() { timeout 300 psql -X -Atq -v ON_ERROR_STOP=1 -d paperboat -c "$1"; }
q_tables="select count(*) from information_schema.tables where table_schema = 'paperboat'"
q_version="select max(version_id) from paperboat.goose_db_version where is_applied"
q_users="select count(*) from paperboat.users"
if [ -z "$at" ]; then
  tables=$(live_sql "$q_tables") version=$(live_sql "$q_version") users=$(live_sql "$q_users")
  target=$(live_sql "select to_char(clock_timestamp() at time zone 'UTC', 'YYYY-MM-DD HH24:MI:SS.US')")
  live_sql 'select pg_current_xact_id()' >/dev/null  # a commit after the target: replay stops at it
else
  target=$at
fi
timeout 600 pgbackrest --stanza=paperboat check  # switches WAL and waits until the target is in the repository

echo "restore-test: restoring to $target UTC into $dir"
install -d -m 700 "$dir"
timeout 4h pgbackrest --stanza=paperboat --pg1-path="$dir" --type=time --target="$target+00" \
  --target-action=promote --archive-mode=off restore
touch "$dir/postgresql.conf"  # Debian keeps the configuration in /etc; settings below are given on the command line
# hot_standby=off: no connections before the promote, and no check against the live max_connections.
timeout 4h "$bin/pg_ctl" -D "$dir" -l "$dir/server.log" -w -t 14000 -o "-p $port -c listen_addresses='' \
  -c unix_socket_directories=$dir -c archive_mode=off -c hot_standby=off \
  -c hba_file=$etc/pg_hba.conf -c ident_file=$etc/pg_ident.conf" start 9>&-  # the server must not hold the lock
restored_sql() { timeout 300 psql -X -Atq -v ON_ERROR_STOP=1 -h "$dir" -p "$port" -d paperboat -c "$1"; }
# pg_ctl -w returns before recovery ends when hot standby is off: wait for the promote (connections open only then).
deadline=$(( $(date +%s) + 14400 ))
until [ "$(restored_sql 'select pg_is_in_recovery()' 2>/dev/null)" = f ]; do
  "$bin/pg_ctl" -D "$dir" status >/dev/null || { echo "restore-test: the restored server stopped in recovery" >&2; exit 1; }
  [ "$(date +%s)" -lt "$deadline" ] || { echo "restore-test: not promoted after 4 h of replay" >&2; exit 1; }
  sleep 5
done
r_tables=$(restored_sql "$q_tables") r_version=$(restored_sql "$q_version") r_users=$(restored_sql "$q_users")
echo "restore-test: restored to $target UTC: $r_tables tables, migration $r_version, $r_users users"
# The issuer epoch a real restore runs (README "Restore" step 4) applies to this schema; the copy is deleted anyway.
timeout 300 psql -X -q -v ON_ERROR_STOP=1 -h "$dir" -p "$port" -d paperboat -f /usr/local/share/paperboat/issuer-epoch.sql
[ -z "$at" ] || exit 0
[ "$r_tables" = "$tables" ] || { echo "restore-test: $r_tables tables restored, live has $tables" >&2; exit 1; }
[ "$r_version" = "$version" ] || { echo "restore-test: migration $r_version restored, live is at $version" >&2; exit 1; }
# Rows committed between the live count and the target may differ; a lost backup chain differs by far more.
diff=$(( r_users > users ? r_users - users : users - r_users ))
[ "$users" -gt 0 ] && [ "$diff" -le $(( users / 100 + 10 )) ] ||
  { echo "restore-test: $r_users users restored, live has $users" >&2; exit 1; }
echo "restore-test: PASS (tables, migration version and users match the live database)"
