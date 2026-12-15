#!/bin/sh
# Runs on the database host: replaces the database with a release backup (deploy/README.md "Restore from the release
# backup"). Never automatic. It refuses while the application role holds a connection to the database: stop every server
# first (`systemctl stop paperboat-selfhost` and every paperboat-pbh-*-server-* container on the server host). The current database is kept, renamed
# <database>_before_<time>, so the restore itself loses nothing; drop it by hand once the restored one serves.
set -eu
[ "$#" = 1 ] && [ -f "$1" ] && [ ! -L "$1" ] || { echo 'Provide one regular database dump file.' >&2; exit 2; }
dump=$1
database=${PAPERBOAT_DATABASE:-paperboat}
role=${PAPERBOAT_DATABASE_ROLE:-paperboat}
scratch=${database}_restore
cd /
pg() { timeout 60 runuser -u postgres -- psql -X -d postgres -v ON_ERROR_STOP=1 -Atq "$@"; }
refuse_connected() {
  connected=$(pg -v db="$database" -v role="$role" <<'SQL'
SELECT count(*) FROM pg_stat_activity WHERE datname = :'db' AND usename = :'role';
SQL
)
  [ "$connected" = 0 ] || { echo "Refused: $connected connection(s) of $role to $database; stop every server first. $database is unchanged." >&2; exit 1; }
}
refuse_connected
# Refuse an existing scratch database rather than replacing another operator's state.
timeout 30 runuser -u postgres -- createdb "$scratch"
if ! timeout 3600 runuser -u postgres -- pg_restore -d "$scratch" --exit-on-error < "$dump"; then
  timeout 30 runuser -u postgres -- dropdb --force "$scratch" || true
  echo "Restore failed; $database is unchanged." >&2
  exit 1
fi
refuse_connected  # again: a server may have started during the restore
kept=${database}_before_$(date -u +%Y%m%dT%H%M%SZ)
# One transaction: both renames or neither, so a failed second one never leaves no database.
pg -1 -v db="$database" -v kept="$kept" -v scratch="$scratch" <<'SQL'
ALTER DATABASE :"db" RENAME TO :"kept";
ALTER DATABASE :"scratch" RENAME TO :"db";
SQL
echo "Restored $database from $dump; the replaced database is kept as $kept."
