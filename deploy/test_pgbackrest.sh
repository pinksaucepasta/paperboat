#!/bin/sh
# Round trip of helper/internal/database/backup.sh in a throwaway postgres:17 container (policy CI job; needs docker): setup against an
# SFTP repository in the same container (as the Storage Box: key, strict host key, encrypted), a full and a diff backup,
# verify, both restore tests, the refusal while a client is connected, and a real restore to a point in time. Then the two-step restore
# pbh uses: given up, stopped halfway, and onto a second, empty cluster, which is refused as long as it holds anything.
set -eu
cd "$(dirname "$0")"
ct=pgbackrest-test-$$
trap 'docker rm -fv "$ct" >/dev/null 2>&1' EXIT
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
  create table paperboat.user_machines (id text, deleted_at timestamptz, revoked_at timestamptz);
  insert into paperboat.user_machines values ('a', null, null), ('b', null, null), ('gone', now(), null);
  create table paperboat.installation_recovery (locked bytea);
  insert into paperboat.installation_recovery values (decode(repeat('ab', 300), 'hex'));
  create table paperboat.peer_network_identities (config_generation bigint);
  insert into paperboat.peer_network_identities values (5);
  create table paperboat.machine_topic_generations (generation bigint);
  create table paperboat.account_topic_base (generation bigint);
  create sequence paperboat.peer_network_virtual_address_seq"

env='PG_VERSION=17
PASSPHRASE=test-only-passphrase
repo1-type=sftp
repo1-path=/home/repo
repo1-sftp-host=127.0.0.1
repo1-sftp-host-port=22
repo1-sftp-host-user=repo
repo1-sftp-private-key-file=/var/lib/postgresql/.ssh/storagebox_ed25519
repo1-sftp-host-key-check-type=strict
repo1-sftp-known-host=/var/lib/postgresql/.ssh/known_hosts
repo1-sftp-host-key-hash-type=sha256'
! echo "$env" | sh /tmp/backup.sh setup 2>/tmp/setup.err || fail "setup went on without the restart archive_mode needs"
grep -q 'needs a Postgres restart' /tmp/setup.err || fail "setup: $(cat /tmp/setup.err)"
pg_ctlcluster 17 main restart
echo "$env" | sh /tmp/backup.sh setup
grep -q 'repo1-cipher-type=aes-256-cbc' /etc/pgbackrest/pgbackrest.conf || fail "repository not encrypted"
! printf '%s\nrepo1-cipher-type=none\n' "$env" | sh /tmp/backup.sh configure 2>/dev/null || fail "encryption can be turned off from outside"
grep -q '^0 1 \* \* \* root paperboat-backup backup auto' /etc/cron.d/paperboat-backup || fail "no schedule"

paperboat-backup backup full
q "insert into paperboat.users values ('before-diff')"
RELEASE=1.2.3 paperboat-backup backup auto
paperboat-backup info > /tmp/info.json
for want in '"type":"diff"' '"computers":"2"' '"users":"51"' '"release":"1.2.3"' '"arch":"'; do
  grep -q "$want" /tmp/info.json || fail "info has no $want: $(cat /tmp/info.json)"
done
q "insert into paperboat.users values ('kept')"
sleep 1; at=$(q "select to_char(now() at time zone 'UTC', 'YYYY-MM-DD HH24:MI:SS')"); sleep 1
q "insert into paperboat.users values ('lost')"
paperboat-backup verify
paperboat-backup restore-test | tee /tmp/rt.out; grep -q 'restore-test: PASS' /tmp/rt.out || fail "restore-test"
paperboat-backup restore-test "$at" | grep -q "holds 7 tables, migration 700, 52 users" || fail "restore-test $at"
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

# Given up: the present state is back, and the repository never saw the restored one's timeline.
q "insert into paperboat.users values ('present')"
timeline() { q "select timeline_id from pg_control_checkpoint()"; }
q checkpoint; before=$(timeline)
paperboat-backup restore-back "$at"
[ "$(q "select count(*) from paperboat.users where id = 'present'")" = 0 ] || fail "restore-back did not go back"
[ "$(q 'show archive_mode')" = off ] || fail "a restore that is not accepted archives"
! paperboat-backup restore-back latest 2>/dev/null || fail "a second restore over an unfinished one"
! paperboat-backup backup diff 2>/dev/null || fail "a backup of an unfinished restore"
paperboat-backup restore-undo
[ "$(q "select count(*) from paperboat.users where id = 'present'")" = 1 ] || fail "restore-undo lost the present state"
q checkpoint; [ "$(timeline)" = "$before" ] || fail "timeline $(timeline) after restore-undo, was $before"
q "insert into paperboat.users values ('after-undo')"; runuser -u postgres -- pgbackrest --stanza=paperboat check
# The database is never deleted before it is safely kept aside: mv fails, or a signal comes before, during or after the move.
mkdir /tmp/fake
cat > /tmp/fake/mv <<'MV'
#!/bin/sh
case "$*" in
  *before-restore) [ ! -e /tmp/fake/used ] || exec /bin/mv "$@"; touch /tmp/fake/used ;;
  *) exec /bin/mv "$@" ;;
esac
case $FAKE in
  fails) exit 1 ;;
  before) kill -TERM "$PPID"; exit 143 ;;
  during) kill -TERM "$PPID"; /bin/mv "$@"; exit 143 ;;
  after) /bin/mv "$@"; kill -TERM "$PPID" ;;
esac
MV
chmod +x /tmp/fake/mv
live=/var/lib/postgresql/17/main
for FAKE in fails before during after; do
  export FAKE; rm -f /tmp/fake/used
  ! PATH=/tmp/fake:$PATH paperboat-backup restore-back "$at" >/tmp/move.out 2>&1 || fail "the restore went on although the move: $FAKE"
  [ -e /tmp/fake/used ] || fail "$FAKE: the move was not tried: $(cat /tmp/move.out)"
  [ "$(q "select count(*) from paperboat.users where id = 'after-undo'")" = 1 ] || fail "$FAKE: the database is lost: $(tail -n 5 /tmp/move.out)"
  [ ! -e $live.before-restore ] || fail "$FAKE: the restore is left unfinished"
done
# An undo that was stopped halfway is run again; one more has nothing to undo and deletes nothing.
paperboat-backup restore-back "$at"
pg_ctlcluster 17 main stop && mv $live $live.given-up
paperboat-backup restore-undo
[ "$(q "select count(*) from paperboat.users where id = 'after-undo'")" = 1 ] && [ ! -e $live.given-up ] || fail "an undo run again"
! paperboat-backup restore-undo 2>/dev/null || fail "an undo without a restore"
mkdir $live.before-restore  # not a database: it must never take the place of the live one
! paperboat-backup restore-undo 2>/dev/null || fail "an undo to an empty folder"
rmdir $live.before-restore; [ "$(q 'select 1')" = 1 ] || fail "a refused undo touched the live database"
# Two restores at once: one is refused, and the other one is not disturbed.
paperboat-backup restore-back latest >/tmp/one.out 2>&1 & one=$!
paperboat-backup restore-back latest >/tmp/two.out 2>&1 & two=$!
won=0; wait $one && won=$((won + 1)); wait $two && won=$((won + 1))
[ $won = 1 ] || fail "$won of two restores at once worked: $(tail -n 3 /tmp/one.out /tmp/two.out)"
paperboat-backup restore-undo
[ "$(q "select count(*) from paperboat.users where id = 'after-undo'")" = 1 ] || fail "two restores at once lost the present state"
# A restore that fails (no backup is that old) returns by itself.
! paperboat-backup restore-back '2020-01-01 00:00:00' >/tmp/old.out 2>&1 || fail "restored to before the first backup"
[ "$(q "select count(*) from paperboat.users where id = 'after-undo'")" = 1 ] || fail "a failed restore lost the present state: $(cat /tmp/old.out)"

# Accepted: kept beside it, and a later restore from the OLD full backup finds its way over the change of timeline.
paperboat-backup restore-back latest && paperboat-backup restore-accept
ls -d /var/lib/postgresql/17/main.replaced-* >/dev/null || fail "the replaced database was not kept"
[ "$(q "select count(*) from paperboat.users where id = 'after-undo'")" = 1 ] || fail "latest lost the last row"
q "insert into paperboat.users values ('on-the-new-timeline')"
runuser -u postgres -- pgbackrest --stanza=paperboat check
sleep 1; later=$(q "select to_char(now() at time zone 'UTC', 'YYYY-MM-DD HH24:MI:SS')")
paperboat-backup restore-test "$later" | tee /tmp/rt.out
users=$(q 'select count(*) from paperboat.users'); grep -q ", $users users" /tmp/rt.out || fail "over the timeline change: $(cat /tmp/rt.out)"
paperboat-backup backup full

# A new machine: its own empty cluster. The old one is off.
expect=$(q "select md5(string_agg(id, ',' order by id)) from paperboat.users")
pg_ctlcluster 17 main stop
pg_createcluster 17 fresh --port=5433 >/dev/null
printf '%s\nPG_CLUSTER=fresh\n' "$env" | sh /tmp/backup.sh configure
fq() { runuser -u postgres -- psql -X -Atq -v ON_ERROR_STOP=1 -p 5433 "$@"; }
pg_ctlcluster 17 fresh start
fq -c 'create table precious (id int)' -c 'insert into precious values (1)'
! paperboat-backup restore-empty latest 2>/tmp/full.err || fail "restored over a database with a table"
grep -q 'not empty' /tmp/full.err && [ "$(fq -c 'select count(*) from precious')" = 1 ] || fail "refusal: $(cat /tmp/full.err)"
fq -c 'drop table precious' -c 'create database other'
! paperboat-backup restore-empty latest 2>/dev/null || fail "restored over a machine with another database"
fq -c 'drop database other' -c 'create role paperboat login' -c 'create database paperboat owner paperboat'
paperboat-backup restore-empty latest
[ "$(paperboat-backup locked | base64 -d | wc -c)" = 300 ] || fail "locked keys and settings"
paperboat-backup restore-accept
got=$(fq -d paperboat -c "select md5(string_agg(id, ',' order by id)) from paperboat.users")
[ "$got" = "$expect" ] || fail "the new machine holds other users"
[ -z "$(ls -d /var/lib/postgresql/17/fresh.* 2>/dev/null)" ] || fail "the empty cluster was left behind"
printf '%s\nPG_CLUSTER=fresh\nSCHEDULE=30 * * * *\nRUNNER=pbh database\n' "$env" | sh /tmp/backup.sh setup
grep -q '^30 \* \* \* \* root pbh database backup auto' /etc/cron.d/paperboat-backup || fail "schedule"
paperboat-backup backup auto
echo "test_pgbackrest: PASS (setup, backups, verify, restore tests, PITR, undo, failed and accepted restores, a new machine)"
TEST
