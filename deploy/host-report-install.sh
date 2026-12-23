#!/usr/bin/env bash
# Install or update deploy/host_report.py on one of our own hosts (never on a customer's or a self-hoster's):
#   deploy/host-report-install.sh <ssh target, root> <server|db|console> <status Worker origin> <key file>
# The key file is the one status/deploy.sh reads (host-<name>.key). Running it again replaces the files and restarts the service.
# On the database host it also makes the read-only role the backup check uses: pg_monitor, and sudo for one pgbackrest command.
set -euo pipefail
[ $# -eq 4 ] || { sed -n '2,5p' "$0" >&2; exit 2; }
target=$1 name=$2 url=$3 key=$4
case $name in server | db | console) ;; *) echo "the name must be server, db or console" >&2; exit 2 ;; esac
[[ $url =~ ^https://[A-Za-z0-9.-]+$ ]] || { echo "the status origin must look like https://<host>" >&2; exit 2; }
[ "$(tr -d '\n' < "$key" | wc -c)" -ge 32 ] || { echo "$key must hold a key of 32 characters or more" >&2; exit 2; }
here=$(cd "$(dirname "$0")" && pwd)
files=$(mktemp -d); trap 'rm -rf "$files"' EXIT
cp "$here/host_report.py" "$here/backup_check.py" "$here/paperboat-host-report.service" "$files/"
printf 'STATUS_URL=%s\nHOST_NAME=%s\n' "$url" "$name" > "$files/env"
install -m 600 "$key" "$files/key"
tar -C "$files" -c . | ssh -o BatchMode=yes "$target" 'set -eu; umask 077
  files=$(mktemp -d); trap "rm -rf $files" EXIT; tar -C "$files" -x
  id pbmonitor >/dev/null 2>&1 || useradd --system --shell /usr/sbin/nologin pbmonitor
  install -d -m 755 /usr/local/lib/paperboat-host-report; install -d -m 700 /etc/paperboat-host-report
  install -m 644 "$files/host_report.py" "$files/backup_check.py" /usr/local/lib/paperboat-host-report/
  install -m 600 "$files/env" "$files/key" /etc/paperboat-host-report/
  install -m 644 "$files/paperboat-host-report.service" /etc/systemd/system/
  if grep -qx HOST_NAME=db "$files/env"; then
    cd /
    sudo -u postgres psql -Xqv ON_ERROR_STOP=1 -c "do \$\$ begin if not exists (select 1 from pg_roles where rolname = '"'pbmonitor'"') then create role pbmonitor login; end if; end \$\$" -c "grant pg_monitor to pbmonitor"
    echo "pbmonitor ALL=(postgres) NOPASSWD: /usr/bin/pgbackrest --stanza=paperboat info --output=json" > "$files/sudoers"
    visudo -qcf "$files/sudoers"; install -m 440 "$files/sudoers" /etc/sudoers.d/pbmonitor
  fi
  systemctl daemon-reload; systemctl enable -q paperboat-host-report; systemctl restart paperboat-host-report
  sleep 5; systemctl is-active paperboat-host-report; journalctl -u paperboat-host-report -n 5 --no-pager -o cat --since -10s'
echo "$name reports every minute; a refused report is on the Problems page and in: journalctl -u paperboat-host-report"
