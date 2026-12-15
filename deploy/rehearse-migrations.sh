#!/bin/sh
# usage: rehearse-migrations.sh <server image> <commit> [counts.sql]   Migrates a restored copy of the production
# database with <server image> in a scratch Postgres, and prints the migrate time and, with counts.sql, the row-count
# diff. Refuses an image that was not built from <commit> (its revision label), so a stale tag can never be rehearsed.
# Runs on the server host (pbh, helper/README.md "Server") as a user with sudo; PAPERBOAT_POSTGRES_IMAGE names the
# scratch Postgres (the production major version, default postgres:17).
set -eu
[ "$#" -ge 2 ] || { echo "usage: $0 <server image> <commit> [counts.sql]" >&2; exit 64; }
image=$1 commit=$2 counts=${3:-}
postgres=${PAPERBOAT_POSTGRES_IMAGE:-postgres:17}
dsn_file=/var/lib/paperboat-selfhost/server/secrets/database-url # pbh's copy of the server's database URL
revision=$(sudo -n docker image inspect "$image" --format '{{index .Config.Labels "org.opencontainers.image.revision"}}')
[ "$revision" = "$commit" ] || { echo "$image was built from ${revision:-an unknown commit}, not $commit: a stale tag. Build it again under a new tag; nothing was rehearsed." >&2; exit 1; }
name=pb-scratch-$$
sudo -n docker run -d --name "$name" -e POSTGRES_PASSWORD=scratch -e POSTGRES_DB=paperboat --memory 1536m --memory-swap 1536m \
  "$postgres" >/dev/null
trap 'sudo -n docker rm -f "$name" >/dev/null 2>&1' EXIT
for _ in $(seq 1 60); do sudo -n docker exec "$name" pg_isready -U postgres -d paperboat >/dev/null 2>&1 && break; sleep 1; done
sleep 2
sudo -n docker exec "$name" pg_isready -U postgres -d paperboat >/dev/null
# A fresh dump of the production database (on its own host), taken in the scratch container with the server's database
# URL as libpq variables: nothing secret in argv.
pgenv=$(sudo -n cat "$dsn_file" | python3 -c '
import shlex, sys, urllib.parse
dsn = urllib.parse.urlsplit(sys.stdin.read().strip())
if dsn.scheme not in ("postgres", "postgresql") or not dsn.hostname:
    sys.exit("the database URL is not a postgres:// URL with a host")
env = {"PGHOST": dsn.hostname, "PGPORT": str(dsn.port or 5432), "PGUSER": urllib.parse.unquote(dsn.username or ""),
       "PGPASSWORD": urllib.parse.unquote(dsn.password or ""), "PGDATABASE": urllib.parse.unquote(dsn.path.lstrip("/")),
       "PGCONNECT_TIMEOUT": "10"}
names = {"sslmode": "PGSSLMODE", "sslrootcert": "PGSSLROOTCERT"}
env.update({names[k]: v for k, v in urllib.parse.parse_qsl(dsn.query) if k in names})
for k, v in env.items():
    if v:
        print("export %s=%s" % (k, shlex.quote(v)))') ||
  { echo "rehearse: cannot read the server's database URL ($dsn_file); nothing was rehearsed" >&2; exit 1; }
# A subshell: the production connection settings never stay in this script's environment.
(eval "$pgenv"; sudo -n --preserve-env=PGHOST,PGPORT,PGUSER,PGPASSWORD,PGDATABASE,PGSSLMODE,PGSSLROOTCERT,PGCONNECT_TIMEOUT \
  docker exec -e PGHOST -e PGPORT -e PGUSER -e PGPASSWORD -e PGDATABASE -e PGSSLMODE -e PGSSLROOTCERT -e PGCONNECT_TIMEOUT \
  "$name" pg_dump --format=custom -f /tmp/r.dump)
echo "dumped the production database"
sudo -n docker exec "$name" pg_restore -U postgres -d paperboat --no-owner --exit-on-error /tmp/r.dump
P="sudo -n docker exec -i $name psql -U postgres -d paperboat"
echo "goose before: $($P -At -c "select max(version_id) from paperboat.goose_db_version")"
[ -z "$counts" ] || $P < "$counts" > /tmp/counts-before.txt
s=$(date +%s)
# The image's own migrate on the scratch database's network: nothing but the database setting.
sudo -n docker run --rm --network "container:$name" -e "PAPERBOAT_DATABASE_DSN=postgres://postgres:scratch@127.0.0.1:5432/paperboat?sslmode=disable" \
  "$image" /usr/local/bin/paperboat-server migrate > /tmp/rehearse-migrate.log 2>&1 || rc=$?
tail -n 60 /tmp/rehearse-migrate.log | cut -c1-250
[ "${rc:-0}" -eq 0 ] || { echo "rehearse: migrate failed (exit $rc); full output: /tmp/rehearse-migrate.log" >&2; exit 1; }
echo "full migrate output: /tmp/rehearse-migrate.log"
echo "migrate seconds: $(( $(date +%s) - s ))"
echo "goose after: $($P -At -c "select max(version_id) from paperboat.goose_db_version")"
echo "not-valid constraints left: $($P -At -c "select count(*) from pg_constraint where not convalidated")"
if [ -n "$counts" ]; then $P < "$counts" > /tmp/counts-after.txt; echo "=== count diff"; diff /tmp/counts-before.txt /tmp/counts-after.txt || true; fi
echo REHEARSAL-DONE
