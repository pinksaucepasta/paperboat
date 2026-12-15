#!/bin/sh
# Installs pgBackRest point-in-time backups on the database host from an operator machine (README.md).
# Usage: deploy/pgbackrest/setup.sh ENV_FILE   (idempotent; does not restart Postgres, prints when one is needed)
# ENV_FILE (outside the checkout) sets DB_HOST, PG_VERSION, REPO_HOST, REPO_PORT, REPO_USER, REPO_PATH, PASSPHRASE_FILE.
set -eu
[ $# -eq 1 ] || { echo "usage: $0 ENV_FILE" >&2; exit 2; }
. "$1"
for v in DB_HOST PG_VERSION REPO_HOST REPO_PORT REPO_USER REPO_PATH PASSPHRASE_FILE; do
  eval "[ -n \"\${$v:-}\" ]" || { echo "setup: $v is not set in $1" >&2; exit 2; }
done
[ -s "$PASSPHRASE_FILE" ] || { echo "setup: create $PASSPHRASE_FILE first (openssl rand -base64 48, mode 600)" >&2; exit 2; }
dir=$(dirname "$0")
r() { timeout "${2:-300}" ssh -o BatchMode=yes "$DB_HOST" "$1"; }
pass=$(cat "$PASSPHRASE_FILE")
sed -e "s|@REPO_HOST@|$REPO_HOST|; s|@REPO_PORT@|$REPO_PORT|; s|@REPO_USER@|$REPO_USER|; s|@REPO_PATH@|$REPO_PATH|" \
    -e "s|@PG_VERSION@|$PG_VERSION|" "$dir/pgbackrest.conf.template" |
  PASS=$pass awk '{ gsub("@PASSPHRASE@", ENVIRON["PASS"]) } 1' |  # not in argv: ps would show it
  r 'set -e; DEBIAN_FRONTEND=noninteractive apt-get install -y -q pgbackrest >/dev/null
    install -d -o root -g postgres -m 750 /etc/pgbackrest
    umask 027; cat > /etc/pgbackrest/pgbackrest.conf.new; chown root:postgres /etc/pgbackrest/pgbackrest.conf.new
    mv /etc/pgbackrest/pgbackrest.conf.new /etc/pgbackrest/pgbackrest.conf
    [ ! -f /etc/pgbackrest.conf ] || mv /etc/pgbackrest.conf /etc/pgbackrest.conf.pkgdefault
    install -d -o postgres -g postgres -m 750 /var/spool/pgbackrest /var/log/pgbackrest /var/lib/pgbackrest'
for u in pgbackrest-backup@.service pgbackrest-full.timer pgbackrest-diff.timer pgbackrest-verify.service \
    pgbackrest-verify.timer paperboat-restore-test.service paperboat-restore-test.timer; do
  r "cat > /etc/systemd/system/$u" < "$dir/$u"
done
r 'cat > /usr/local/sbin/paperboat-restore-test.new && chmod 755 /usr/local/sbin/paperboat-restore-test.new &&
  mv /usr/local/sbin/paperboat-restore-test.new /usr/local/sbin/paperboat-restore-test' < "$dir/restore-test.sh"
r 'install -d -m 755 /usr/local/share/paperboat && cat > /usr/local/share/paperboat/issuer-epoch.sql' < "$dir/issuer-epoch.sql"
r 'systemctl daemon-reload && systemctl enable --now pgbackrest-full.timer pgbackrest-diff.timer pgbackrest-verify.timer \
  paperboat-restore-test.timer'
r "sudo -u postgres psql -qAt -c \"alter system set archive_mode=on\" \
  -c \"alter system set archive_command='pgbackrest --stanza=paperboat archive-push %p'\" -c \"alter system set archive_timeout=60\""
if [ "$(r 'sudo -u postgres psql -Atc "show archive_mode"')" != on ]; then
  echo "setup: archive_mode needs a Postgres restart: ssh $DB_HOST systemctl restart postgresql@$PG_VERSION-main, then rerun" >&2
  exit 1
fi
r 'timeout 120 sudo -u postgres pgbackrest --stanza=paperboat stanza-create && timeout 120 sudo -u postgres pgbackrest --stanza=paperboat check'
echo "setup: done. First full backup: ssh $DB_HOST systemctl start --no-block pgbackrest-backup@full.service"
