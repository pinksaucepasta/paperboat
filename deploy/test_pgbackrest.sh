#!/bin/sh
# Round trip of helper/internal/database/backup.sh in a throwaway postgres:17 container (policy CI job; needs docker): setup against an
# SFTP repository in the same container (as the Storage Box: key, strict host key, encrypted), a full and a diff backup,
# verify, both restore tests, the refusal while a client is connected, and a real restore to a point in time.
set -eu
cd "$(dirname "$0")"
ct=pgbackrest-test-$$
trap 'docker rm -f "$ct" >/dev/null 2>&1' EXIT
docker run -d --name "$ct" postgres:17 sleep infinity >/dev/null
docker cp ../helper/internal/database/backup.sh "$ct:/tmp/backup.sh"
docker exec -i "$ct" sh -eu <<'TEST'
fail() { echo "test_pgbackrest: FAIL: $*" >&2; exit 1; }
q() { runuser -u postgres -- psql -X -Atq -v ON_ERROR_STOP=1 -d paperboat -c "$1"; }
apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq openssh-server >/dev/null
useradd -m repo && mkdir -p /run/sshd && ssh-keygen -A >/dev/null && /usr/sbin/sshd
install -d -o postgres -g postgres -m 700 /var/lib/postgresql/.ssh
runuser -u postgres -- ssh-keygen -q -t ed25519 -N '' -f /var/lib/postgresql/.ssh/storagebox_ed25519
install -d -o repo -g repo -m 700 /home/repo/.ssh
install -o repo -g repo -m 600 /var/lib/postgresql/.ssh/storagebox_ed25519.pub /home/repo/.ssh/authorized_keys
ssh-keyscan -q 127.0.0.1 > /var/lib/postgresql/.ssh/known_hosts

pg_createcluster 17 main >/dev/null && pg_ctlcluster 17 main start
runuser -u postgres -- createdb paperboat
q "create schema paperboat;
  create table paperboat.goose_db_version (version_id bigint, is_applied bool);
  insert into paperboat.goose_db_version values (700, true);
  create table paperboat.users (id text);
  insert into paperboat.users select 'u' || g from generate_series(1, 50) g;
  create table paperboat.peer_network_identities (config_generation bigint);
  insert into paperboat.peer_network_identities values (5);
  create table paperboat.machine_topic_generations (generation bigint);
  create table paperboat.account_topic_base (generation bigint);
  create sequence paperboat.peer_network_virtual_address_seq"

env='PG_VERSION=17
REPO_HOST=127.0.0.1
REPO_PORT=22
REPO_USER=repo
REPO_PATH=/home/repo
PASSPHRASE=test-only-passphrase'
! echo "$env" | sh /tmp/backup.sh setup 2>/tmp/setup.err || fail "setup went on without the restart archive_mode needs"
grep -q 'needs a Postgres restart' /tmp/setup.err || fail "setup: $(cat /tmp/setup.err)"
pg_ctlcluster 17 main restart
echo "$env" | sh /tmp/backup.sh setup
grep -q 'repo1-cipher-type=aes-256-cbc' /etc/pgbackrest/pgbackrest.conf || fail "repository not encrypted"
grep -q 'backup full' /etc/cron.d/paperboat-backup || fail "no schedule"

paperboat-backup backup full
q "insert into paperboat.users values ('before-diff')"
paperboat-backup backup diff
q "insert into paperboat.users values ('kept')"
sleep 1; at=$(q "select to_char(now() at time zone 'UTC', 'YYYY-MM-DD HH24:MI:SS')"); sleep 1
q "insert into paperboat.users values ('lost')"
paperboat-backup verify
paperboat-backup restore-test | tee /tmp/rt.out; grep -q 'restore-test: PASS' /tmp/rt.out || fail "restore-test"
paperboat-backup restore-test "$at" | grep -q "holds 5 tables, migration 700, 52 users" || fail "restore-test $at"
[ ! -e /var/lib/postgresql/restoretest ] || fail "restore-test left its copy"

! paperboat-backup restore '2026-19-01 00:00:00' 2>/dev/null || fail "restore took month 19"
[ "$(q 'select 1')" = 1 ] || fail "a refused time stopped Postgres"
runuser -u postgres -- psql -X -d paperboat -c 'select pg_sleep(60)' >/dev/null 2>&1 &
sleep 2
! paperboat-backup restore "$at" 2>/tmp/busy.err || fail "restore ran while a client was connected"
grep -q 'stop every server first' /tmp/busy.err || fail "busy: $(cat /tmp/busy.err)"
q "select pg_terminate_backend(pid) from pg_stat_activity where query like 'select pg_sleep%'" >/dev/null; wait || true

paperboat-backup restore "$at"
[ "$(q "select string_agg(id, ',' order by id) from paperboat.users where id !~ '^u'")" = before-diff,kept ] ||
  fail "restored to $at: $(q "select string_agg(id, ',') from paperboat.users where id !~ '^u'")"
[ "$(q 'select config_generation > 1000000 from paperboat.peer_network_identities')" = t ] || fail "issuer epoch not raised"
runuser -u postgres -- pgbackrest --stanza=paperboat check  # archiving goes on, on the new timeline
paperboat-backup backup full
echo "test_pgbackrest: PASS (setup, full + diff, verify, restore tests, PITR restore to $at)"
TEST
