#!/bin/sh
# The database and file storage of a self-hosted Paperboat on real software (policy CI job; needs docker, sudo and Go):
# helper/internal/database (install, install for another machine, backup places, the scheduled steps behind `pbh database`)
# in throwaway Ubuntu and Debian containers against a real SFTP server, and Garage as pbh starts it, as the S3 place.
# Each step is TestIntegration of the package's test binary. A restore is helper/deploy/test-selfhost-restore.sh.
set -eu
cd "$(dirname "$0")/../.."
work=$(mktemp -d) id=pbsh-$$
cleanup() {
  rc=$?
  trap - EXIT
  [ "$rc" = 0 ] || docker exec "$id-a" sh -c 'tail -n 20 /var/log/postgresql/*.log /var/log/pgbackrest/*.log' >&2 || true
  docker rm -f "$id-a" "$id-b" "$id-c" "$id-sftp" "$id-tls" "$id-plain" >/dev/null 2>&1 || true
  [ ! -s "$work/tracker-name" ] || docker rm -f "$(cat "$work/tracker-name")" >/dev/null 2>&1 || true
  [ ! -s "$work/garage-name" ] || docker rm -f "$(cat "$work/garage-name")" >/dev/null 2>&1 || true
  docker network rm "$id" >/dev/null 2>&1 || true
  sudo rm -rf "$work"
  exit "$rc"
}
trap cleanup EXIT
fail() { echo "test-selfhost-database: FAIL: $*" >&2; exit 1; }
step() { echo "test-selfhost-database: $*"; }

(
  cd helper
  CGO_ENABLED=0 go build -trimpath -o "$work/pbh" ./cmd/pbh
  CGO_ENABLED=0 go test -c -o "$work/pbit" ./internal/database
  CGO_ENABLED=0 go test -c -o "$work/storageit" ./internal/containers
)
docker network create "$id" >/dev/null
gateway=$(docker network inspect -f '{{(index .IPAM.Config 0).Gateway}}' "$id")
start() {
  docker run -d --name "$id-$1" --network "$id" "$2" sleep infinity >/dev/null
  # a container runs no systemd: pbh's daemon-reload has nothing to reload there
  docker exec -u 0 "$id-$1" sh -c 'printf "#!/bin/sh\n" >/usr/local/bin/systemctl && chmod 755 /usr/local/bin/systemctl'
}
address() { docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$id-$1"; }
start a ubuntu:24.04
start b debian:13
start c debian:12
start sftp debian:12
for c in a b c; do
  docker cp "$work/pbit" "$id-$c:/usr/local/bin/pbit"
  docker cp "$work/pbh" "$id-$c:/usr/local/bin/pbh"
done

# it MACHINE STEP [NAME=value ...]: one step; prints what the step answers.
it() {
  m=$1 s=$2
  shift 2
  n=$#
  while [ "$n" -gt 0 ]; do set -- "$@" -e "$1"; shift; n=$((n - 1)); done
  docker exec -e "PB_IT=$s" "$@" "$id-$m" /usr/local/bin/pbit -test.run '^TestIntegration$' -test.v >"$work/out" 2>&1 ||
    { cat "$work/out" >&2; fail "$s on $m"; }
  sed -n 's/^IT://p' "$work/out"
}
on() { m=$1; shift; docker exec "$id-$m" "$@"; }
q() { docker exec "$id-a" runuser -u postgres -- psql -X -Atq -v ON_ERROR_STOP=1 -d "${db:-paperboat}" -c "$1"; }
started() { q 'select pg_postmaster_start_time()'; }
backups() { on a runuser -u postgres -- pgbackrest --stanza=paperboat info --output=json | grep -o '"label"' | wc -l; }

step "install, twice"
dsn=$(it a install)
case $dsn in postgres://paperboat:*@127.0.0.1:5432/paperboat\?sslmode=disable) ;; *) fail "unexpected connection string" ;; esac
q "create schema paperboat authorization paperboat;
  create table paperboat.goose_db_version (version_id bigint, is_applied bool);
  insert into paperboat.goose_db_version values (930, true);
  create table paperboat.users (id text);
  insert into paperboat.users select 'u' || g from generate_series(1, 50) g;
  create table paperboat.peer_network_identities (config_generation bigint);
  create table paperboat.machine_topic_generations (generation bigint);
  create table paperboat.account_topic_base (generation bigint);
  create sequence paperboat.peer_network_virtual_address_seq"
before=$(started)
[ "$(it a install)" = "$dsn" ] || fail "the second install gave another connection string"
[ "$(started)" = "$before" ] || fail "the second install restarted the database"
[ "$(q 'select count(*) from paperboat.users')" = 50 ] || fail "data lost"
[ "$(on a pg_lsclusters -h | awk '{ print $2 }')" = paperboat ] || fail "another cluster appeared"
[ "$(q 'show data_checksums')" = on ] || fail "no data checksums"
[ "$(q "select datlocprovider::text || datlocale from pg_database where datname = 'paperboat'")" = bC.UTF-8 ] || fail "not the built-in locale"
on a pg_ctlcluster 17 paperboat stop
[ "$(it a install)" = "$dsn" ] || fail "install over a stopped database"

step "the error tracker's database"
tracker=$(it a tracker "IT_DSN=$dsn")
case $tracker in postgres://glitchtip:*@127.0.0.1:5432/glitchtip\?sslmode=disable) ;; *) fail "unexpected connection string of the tracker" ;; esac
[ "$(it a tracker "IT_DSN=$dsn")" = "$tracker" ] || fail "the second time gave another connection string"
[ "$(it a install)" = "$dsn" ] || fail "the tracker changed Paperboat's connection string"
as() { on a psql -X -Atq "$1" -c "$2" 2>&1; }
[ "$(as "$tracker" 'create table mine (id int); drop table mine; select 1')" = 1 ] || fail "the tracker cannot make tables"
as "$(echo "$tracker" | sed 's,/glitchtip?,/paperboat?,')" 'select 1' | grep -q 'permission denied for database' || fail "the tracker opens Paperboat's database"
as "$(echo "$dsn" | sed 's,/paperboat?,/glitchtip?,')" 'select 1' | grep -q 'permission denied for database' || fail "Paperboat opens the tracker's database"

step "an existing database"
db=postgres q 'create database empty owner paperboat'
empty=$(echo "$dsn" | sed 's,/paperboat?,/empty?,')
[ "$(it a check-existing "IT_DSN=$empty")" = ok ] || fail "an empty database was refused: $(cat "$work/out")"
db=empty q 'create table other (id int)'
it a check-existing "IT_DSN=$empty" | grep -q 'not empty' || fail "a database with other data was taken"

step "SFTP as the place"
on sftp sh -euc 'apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq openssh-server >/dev/null
  useradd -m repo && install -d -o repo -g repo -m 700 /home/repo/.ssh && mkdir -p /run/sshd && ssh-keygen -A >/dev/null && /usr/sbin/sshd'
ssh-keygen -q -t ed25519 -N '' -f "$work/id"
docker cp "$work/id.pub" "$id-sftp:/home/repo/.ssh/authorized_keys"
on sftp chown repo:repo /home/repo/.ssh/authorized_keys
for c in a c; do docker cp "$work/id" "$id-$c:/root/id"; done
sftp=$id-sftp # by name: the address may change when the container is started again
hostkey=$(it a host-key "IT_HOST=$sftp" IT_PORT=22)
P=PAPERBOAT_BACKUP_TO_
sftp_place() { # STEP MACHINE [NAME=value ...]
  s=$1 m=$2
  shift 2
  it "$m" "$s" ${P}TYPE=sftp "${P}HOST=$sftp" ${P}USER=repo ${P}PRIVATE_KEY_FILE=/root/id "${P}HOST_KEY=$hostkey" \
    ${P}PATH=/home/repo/boat "$@"
}
[ "$(sftp_place test-place a)" = ok ] || fail "SFTP test"
sftp_place set-backups a >/dev/null # the server has not made its tables yet: the times everybody starts with
on a grep -q '^0 1 \* \* \* root pbh database backup auto' /etc/cron.d/paperboat-backup || fail "cron does not call pbh"
on a grep -q 'repo1-cipher-type=aes-256-cbc' /etc/pgbackrest/pgbackrest.conf || fail "not encrypted"
[ "$(backups)" = 1 ] || fail "no first full backup"
before=$(started)
sftp_place set-backups a >/dev/null
[ "$(started)$(backups)" = "${before}1" ] || fail "nothing changed, yet something was done"
[ "$(sftp_place test-place a)" = ok ] || fail "our own backups were called foreign"
[ "$(sftp_place test-place c)" = foreign ] || fail "another Paperboat's backups were not refused"

step "the times of the admin panel"
[ "$(q 'show archive_timeout')" = 0 ] || fail "every change is saved, but nobody asked"
q "create table paperboat.installation_settings (name text primary key, value jsonb)"
plan() { # JSON: what an admin sets, and the check that cron runs every five minutes
  q "insert into paperboat.installation_settings values ('backups', '$1') on conflict (name) do update set value = excluded.value"
  on a pbh database check >"$work/out" 2>&1 || { cat "$work/out" >&2; fail "pbh database check"; }
}
runs() { on a grep -qF "$1 root pbh database backup auto" /etc/cron.d/paperboat-backup; }
plan '{"schedule":"0 1 * * *","any_second":true,"keep_days":28}'
if [ "$(q 'show archive_timeout')" != 1min ] || ! on a grep -q 'retention-full=28' /etc/pgbackrest/pgbackrest.conf; then fail "the times of the panel are not in use"; fi
plan '{"schedule":"0 */6 * * *","any_second":true,"keep_days":28}'
runs '0 */6 * * *' || fail "a changed schedule is not in use"
plan '{"schedule":"* * * * * root x","any_second":true,"keep_days":28}' # nobody can set it, and it would be a command
if ! runs '0 */6 * * *' || on a grep -q 'root x' /etc/cron.d/paperboat-backup; then fail "a wrong schedule changed something"; fi
q "alter table paperboat.installation_settings rename to away" # nobody says anything: the last times stay
on a pbh database check >/dev/null 2>&1 || true
sftp_place set-backups a >/dev/null
runs '0 */6 * * *' || fail "without an answer the last times are gone"
q "alter table paperboat.away rename to installation_settings"
plan '{"schedule":"0 1 * * *","any_second":true,"keep_days":28}'

step "the scheduled steps"
for s in "backup auto" verify restore-test check; do
  # shellcheck disable=SC2086 # two words
  on a pbh database $s >"$work/out" 2>&1 || { cat "$work/out" >&2; fail "pbh database $s"; }
done
healthy() {
  on a cat /var/lib/paperboat/backup/state.json >"$work/state"
  for want in '"problems":{}' '"last_good_at":"20'; do
    grep -q "$want" "$work/state" || fail "$1: state is $(cat "$work/state")"
  done
  ! grep -q failed_at "$work/state" || fail "$1: state is $(cat "$work/state")"
}
healthy "after the scheduled steps"

step "changes dropped while the place is away make a new full backup, once"
on a sed -i 's/^archive-push-queue-max=.*/archive-push-queue-max=1MiB/' /etc/pgbackrest/pgbackrest.conf
docker stop -t 1 "$id-sftp" >/dev/null
tries=0
until on a grep -q 'dropped WAL file' /var/log/pgbackrest/paperboat-archive-push-async.log 2>/dev/null; do
  q 'create table if not exists fill (t text); insert into fill select repeat(md5(g::text), 50) from generate_series(1, 2000) g' >/dev/null
  q 'select pg_switch_wal()' >/dev/null
  tries=$((tries + 1))
  [ "$tries" -lt 60 ] || fail "nothing was dropped"
  sleep 2
done
docker start "$id-sftp" >/dev/null
on sftp /usr/sbin/sshd
# A queue smaller than one WAL file (16 MiB) drops all of them for good; a real one is 1 GiB or more.
on a sed -i 's/^archive-push-queue-max=.*/archive-push-queue-max=1GiB/' /etc/pgbackrest/pgbackrest.conf
full=$(backups)
on a pbh database check >"$work/out" 2>&1 || { cat "$work/out" >&2; fail "check after a drop"; }
grep -q 'making a new full backup' "$work/out" || fail "no full backup after dropped changes: $(cat "$work/out")"
[ "$(backups)" -gt "$full" ] || fail "the full backup is missing: $(cat "$work/out")"
full=$(backups)
on a pbh database check >"$work/out" 2>&1
[ "$(backups)" = "$full" ] || fail "a second full backup for the same drop"

step "Garage as pbh runs it, then the backups move there"
# shellcheck disable=SC2024 # the output file is ours, only the test needs root
sudo PB_IT_STORAGE="$work/state-dir" "$work/storageit" -test.run '^TestStorageIntegration$' -test.v >"$work/garage" 2>&1 ||
  { cat "$work/garage" >&2; fail "Garage"; }
value() { sed -n "s/^IT:$1=//p" "$work/garage"; }
value NAME >"$work/garage-name"
openssl req -x509 -newkey rsa:2048 -nodes -days 2 -keyout "$work/ca.key" -out "$work/ca.crt" -subj /CN=test-ca >/dev/null 2>&1
openssl req -newkey rsa:2048 -nodes -keyout "$work/tls.key" -out "$work/tls.csr" -subj /CN=garage >/dev/null 2>&1
printf 'subjectAltName=IP:%s\n' "$gateway" >"$work/ext"
openssl x509 -req -in "$work/tls.csr" -CA "$work/ca.crt" -CAkey "$work/ca.key" -CAcreateserial -days 2 -extfile "$work/ext" \
  -out "$work/tls.crt" >/dev/null 2>&1
cat "$work/tls.crt" "$work/tls.key" >"$work/tls.pem"
# pgBackRest talks to S3 over TLS only; Garage speaks plain HTTP on loopback, as behind pbh's proxy.
docker run -d --name "$id-tls" --network host debian:12 sh -c 'apt-get update -qq && apt-get install -y -qq socat >/dev/null &&
  exec socat OPENSSL-LISTEN:3943,reuseaddr,fork,cert=/tls.pem,verify=0 TCP:127.0.0.1:3900' >/dev/null
docker cp "$work/tls.pem" "$id-tls:/tls.pem"
tries=0
until openssl s_client -connect "$gateway:3943" </dev/null >/dev/null 2>&1; do
  tries=$((tries + 1))
  [ "$tries" -lt 60 ] || fail "the TLS proxy did not start: $(docker logs "$id-tls" 2>&1 | tail -n 5)"
  sleep 2
done
docker cp "$work/ca.crt" "$id-a:/usr/local/share/ca-certificates/test-ca.crt"
on a update-ca-certificates >/dev/null
s3_place() { # STEP [NAME=value ...]
  s=$1
  shift
  it a "$s" ${P}TYPE=s3 "${P}ENDPOINT=$gateway:3943" ${P}REGION=garage "${P}BUCKET=$(value BUCKET)" "${P}ACCESS_KEY=$(value ACCESS)" \
    "${P}SECRET_KEY=$(value SECRET)" ${P}PATH_STYLE=true "$@"
}
[ "$(s3_place test-place)" = ok ] || fail "S3 test"
s3_place set-backups >/dev/null
on a grep -q 'repo1-type=s3' /etc/pgbackrest/pgbackrest.conf || fail "the new place is not configured"
! on a grep -q 'repo2-\|sftp' /etc/pgbackrest/pgbackrest.conf || fail "the old place is still configured"
[ "$(backups)" -ge 1 ] || fail "no full backup at the new place"
on sftp test -d /home/repo/boat/backup/paperboat || fail "the backups at the old place were deleted"

step "a second place on a disk"
on a mkdir -p /mnt/nas
s3_place set-backups PAPERBOAT_BACKUP_ALSO_TO_TYPE=disk PAPERBOAT_BACKUP_ALSO_TO_DIR=/mnt/nas >/dev/null
on a test -d /mnt/nas/paperboat/backup/paperboat || fail "nothing on the disk"
healthy "with two places"

step "backups off"
it a set-backups >/dev/null
! on a test -e /etc/cron.d/paperboat-backup || fail "the schedule stayed"
[ "$(q 'show archive_mode')" = off ] || fail "archiving stayed on"
on a test -d /mnt/nas/paperboat/backup/paperboat || fail "turning backups off deleted them"

step "the database lets in the error tracker's machine, and nobody else"
guest=$(it a install-guest "IT_LISTEN=$(address a)" "IT_FROM=$(address b)")
case $guest in postgres://glitchtip:*@"$(address a)":5432/glitchtip\?sslmode=verify-full) ;; *) fail "unexpected connection string of the tracker's machine: $guest" ;; esac
docker cp "$id-a:/root/ca.crt" "$work/db-ca.crt"
for c in b c; do docker cp "$work/db-ca.crt" "$id-$c:/root/ca.crt"; done
[ "$(it b check-existing "IT_DSN=$guest&sslrootcert=/root/ca.crt")" = ok ] || fail "the tracker's machine is refused: $(cat "$work/out")"
it b check-existing "IT_DSN=$(echo "$guest" | sed s/verify-full/disable/)" | grep -q refused || fail "the tracker's machine connected without TLS"
it c check-existing "IT_DSN=$guest&sslrootcert=/root/ca.crt" | grep -q refused || fail "another machine opened the tracker's database"
it b check-existing "IT_DSN=$(echo "$dsn" | sed "s,127.0.0.1,$(address a),;s/sslmode=disable/sslmode=verify-full/")&sslrootcert=/root/ca.crt" | grep -q refused || fail "the tracker's machine opened Paperboat's database"
[ "$(as "$dsn" 'select 1')" = 1 ] || fail "Paperboat lost its own way in"
before=$(started)
it a install-guest IT_LISTEN=192.0.2.200 "IT_FROM=$(address b)" >/dev/null # an address this machine has not: PostgreSQL still listens on 127.0.0.1
[ "$(as "$dsn" 'select 1')" = 1 ] || fail "a wrong address stopped the database"
on a sh -c 'echo "nonsense = 1" >/etc/postgresql/17/paperboat/conf.d/zz-broken.conf' # no start with any settings
it a install-guest "IT_LISTEN=$(address a)" "IT_FROM=$(address b)" | grep -q refused || fail "a restart that failed was not said"
on a grep -q 192.0.2.200 /etc/postgresql/17/paperboat/conf.d/paperboat.conf || fail "the settings from before are not back"
on a rm /etc/postgresql/17/paperboat/conf.d/zz-broken.conf
[ "$(it a install)" = "$dsn" ] || fail "closing it changed Paperboat's connection string"
[ "$(started)" != "$before" ] || fail "nothing was closed"
it b check-existing "IT_DSN=$guest&sslrootcert=/root/ca.crt" | grep -q refused || fail "the database is still open"

step "the database for another machine"
remote=$(it a install-for "IT_LISTEN=$(address a)" "IT_FROM=$(address b)")
case $remote in *sslmode=verify-full*) ;; *) fail "not verify-full: $remote" ;; esac
docker cp "$id-a:/root/ca.crt" "$work/db-ca.crt"
for c in b c; do docker cp "$work/db-ca.crt" "$id-$c:/root/ca.crt"; done
[ "$(it b check-existing "IT_DSN=$remote&sslrootcert=/root/ca.crt")" = ok ] || fail "refused over TLS: $(cat "$work/out")"
it b check-existing "IT_DSN=$(echo "$remote" | sed s/verify-full/disable/)" | grep -q refused || fail "connected without TLS"
it b check-existing "IT_DSN=$remote" | grep -q refused || fail "connected without checking the certificate"
it c check-existing "IT_DSN=$remote&sslrootcert=/root/ca.crt" | grep -q refused || fail "another address connected"

step "GlitchTip as pbh runs it, over TLS in the database of another machine"
remote=$(it a install-for "IT_LISTEN=$(address a)" "IT_FROM=$gateway") # it runs on this machine's network
glitchtip() { # [NAME=value]
  # shellcheck disable=SC2024 # the output file is ours, only the test needs root
  sudo env PB_IT_TRACKER="$work/state-dir" "IT_DSN=$(it a tracker "IT_DSN=$remote")&sslrootcert=$work/db-ca.crt" "$@" \
    "$work/storageit" -test.run '^TestTrackerIntegration$' -test.v >"$work/tracker" 2>&1 || {
    cat "$work/tracker" >&2
    docker ps -aq --filter ancestor="$(sed -n 's/.*trackerImage *= "\(.*\)"/\1/p' helper/internal/containers/tracker.go)" | xargs -r -n1 docker logs --tail 60 >&2
    fail "GlitchTip"
  }
}
glitchtip
sed -n 's/^IT:NAME=//p' "$work/tracker" >"$work/tracker-name"
[ "$(q 'show max_connections') $(q "select rolconnlimit from pg_roles where rolname = 'glitchtip'")" = "155 25" ] || fail "the tracker can take Paperboat's connections"
[ "$(q 'show max_locks_per_transaction')" = 512 ] || fail "not enough locks for the tracker"
docker stats --no-stream --format 'measured: GlitchTip uses {{.MemUsage}}' "$(cat "$work/tracker-name")"
echo "measured: database $(db=glitchtip q 'select pg_size_pretty(pg_database_size(current_database()))'), connections $(q "select count(*) from pg_stat_activity where usename = 'glitchtip'"), Paperboat's shared memory $(q 'show shared_memory_size')"
q "select 1 from pg_stat_activity where usename = 'glitchtip' having count(*) > 8" | grep -q 1 && fail "too many connections"
db=glitchtip q "insert into projects_issueeventprojecthourlystatistic (project_id, organization_id, date, count) select id, organization_id, date_trunc('hour', now()), 5000 from projects_project where id = 5
  on conflict (project_id, organization_id, date) do update set count = 5000"
sudo cat "$work/state-dir/limits.sql" | docker exec -i "$id-a" runuser -u postgres -- psql -X -q -v ON_ERROR_STOP=1 -d glitchtip
glitchtip IT_FULL=1
docker rm -f "$(cat "$work/tracker-name")" >/dev/null

step "a database of the owner without TLS"
docker run -d --name "$id-plain" --network "$id" -e POSTGRES_PASSWORD=pw postgres:17 >/dev/null
for _ in $(seq 60); do docker exec "$id-plain" pg_isready -h 127.0.0.1 -U postgres -q && break; sleep 1; done
plain="postgres://postgres:pw@$(address plain):5432/postgres"
[ "$(it b check-existing "IT_DSN=$plain")" = ok ] || fail "a string without sslmode was refused: $(cat "$work/out")"
it b check-existing "IT_DSN=$plain?sslmode=require" | grep -q refused || fail "sslmode=require connected without TLS"
docker exec "$id-plain" psql -U postgres -qc "create role boat login password 'pw' createrole createdb" -c "create database boat owner boat"
boat="postgres://boat:pw@$(address plain):5432/boat"
# Somebody in template1 lets no database be made: what the server's user was given for it is taken back.
docker exec -d "$id-plain" psql -U postgres -d template1 -c 'select pg_sleep(600)'
sleep 1
! docker exec -e PB_IT=tracker-elsewhere -e "IT_DSN=$boat" "$id-b" pbit -test.run '^TestIntegration$' >"$work/out" 2>&1 || fail "a database was made from a template in use"
grep -q 'the user boat may not make it' "$work/out" || fail "$(cat "$work/out")"
[ "$(docker exec "$id-plain" psql -U postgres -Atqc "select count(*) from pg_roles where rolname = 'glitchtip'" -c "select count(*) from pg_auth_members where member = 'boat'::regrole and set_option" | xargs)" = "1 0" ] || fail "the server's user can still act as the tracker's"
docker exec "$id-plain" psql -U postgres -qc "select pg_terminate_backend(pid) from pg_stat_activity where datname = 'template1'" >/dev/null
theirs=$(it b tracker-elsewhere "IT_DSN=$boat")
[ "$theirs" = "postgres://glitchtip:tracker-pw@$(address plain):5432/glitchtip" ] || fail "unexpected connection string of the tracker: $theirs"
[ "$(it b tracker-elsewhere "IT_DSN=$boat")" = "$theirs" ] || fail "the second time gave another connection string"
[ "$(as "$theirs" 'create table events (id int); select 1')" = 1 ] || fail "the tracker cannot make tables"
as "$(echo "$boat" | sed 's,/boat$,/glitchtip,')" 'select count(*) from events' | grep -q 'permission denied' || fail "the server's user reads the tracker's database"

step "uninstall"
on a mkdir /var/lib/postgresql/17/paperboat.before-restore
! docker exec -e PB_IT=uninstall "$id-a" pbit -test.run '^TestIntegration$' >"$work/out" 2>&1 || fail "uninstalled during a restore"
grep -q 'finish or undo the restore first' "$work/out" || fail "$(cat "$work/out")"
on a rmdir /var/lib/postgresql/17/paperboat.before-restore
on a mkdir /var/lib/postgresql/17/paperboat.replaced-20261224T000000Z
it a uninstall IT_KEEP=true >/dev/null
on a test -d /var/lib/postgresql/17/paperboat.replaced-20261224T000000Z || fail "keeping data removed a replaced copy"
[ "$(it a install)" = "$dsn" ] || fail "install after an uninstall that kept the data"
[ "$(q 'select count(*) from paperboat.users')" = 50 ] || fail "data lost by uninstall"
it a uninstall IT_KEEP=false >/dev/null
[ -z "$(on a pg_lsclusters -h)" ] || fail "the cluster is still there"
! on a test -e /var/lib/postgresql/17/paperboat.replaced-20261224T000000Z || fail "a replaced copy is left"
on a test -d /mnt/nas/paperboat/backup/paperboat || fail "uninstall deleted backups at a place"
echo "test-selfhost-database: PASS"
