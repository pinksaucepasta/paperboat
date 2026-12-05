# Database point-in-time backups (pgBackRest)

Production Postgres has two backup layers:
- **pgBackRest** (this folder): WAL archiving plus weekly full and daily differential backups to an off-site SFTP
  repository (a Hetzner Storage Box sub-account), encrypted with aes-256-cbc. Restores to any second in the last ~14 days.
- **paperboat-backup.timer** (`deploy/backup-database.sh`): daily local pg_dump, 7 days, unchanged.

## Configuration (outside the checkout)
An env file on the operator machine, mode 600, read by `setup.sh`:

    DB_HOST=root@<database host>
    PG_VERSION=17
    REPO_HOST=<sub-account>.your-storagebox.de
    REPO_PORT=23
    REPO_USER=<sub-account>
    REPO_PATH=/home            # the sub-account home inside its SFTP chroot; "/" is not writable
    PASSPHRASE_FILE=<path>     # repo cipher passphrase, mode 600: openssl rand -base64 48

The passphrase lives only in that file and in `/etc/pgbackrest/pgbackrest.conf` (640 root:postgres) on the database
host. Losing both makes every backup unreadable.

Before `setup.sh`, on the database host: the postgres user holds the SFTP key `~postgres/.ssh/storagebox_ed25519`,
its public half is installed on the sub-account, and the repo host key is in `~postgres/.ssh/known_hosts`
(`sudo -u postgres ssh-keyscan -p 23 <host>`; checked strictly).

## Setup

    deploy/pgbackrest/setup.sh <env file>

Installs pgbackrest from the PGDG apt repo, renders `pgbackrest.conf.template`, installs the systemd units, sets
`archive_mode=on`, `archive_command`, `archive_timeout=60` with ALTER SYSTEM, then `stanza-create` and `check`.
`archive_mode` needs one Postgres restart; the script stops and says so, rerun it after the restart. Then start the
first full backup: `systemctl start --no-block pgbackrest-backup@full.service`.

Settings: stanza `paperboat`, 2 fulls kept (~14 days) with all WAL between, zstd, process-max=2, async archive-push
(spool `/var/spool/pgbackrest`, keep it). Logs in `/var/log/pgbackrest/`.

## Timers (database host)
- `pgbackrest-full.timer`: Sun 01:00 UTC -> `pgbackrest-backup@full.service`
- `pgbackrest-diff.timer`: Mon-Sat 01:00 UTC -> `pgbackrest-backup@diff.service`

## Alerts
`paperboat-backup-watch.timer` + `.service`: user units on the canary host (next to `paperboat-canary.timer`), every
5 minutes. `backup_watch.sh` connects to `BACKUP_DB_HOST` (set in `paperboat-canary.env`) and reports a failed
`pgbackrest-backup@*` unit, a failing archive-push (`pg_stat_archiver`), no WAL archived for 60 minutes, or an
host unreachable for 3 checks in a row. Each change goes once to the canary channel, as canary.py does: `alerts.log` and
`t3 thread send $CANARY_ALERT_THREAD` (the alerts relay's watcher thread). After installing, prove delivery once:
`env $(grep ^CANARY_ALERT_THREAD= ~/.config/paperboat-alerts-relay.env) ~/.local/lib/paperboat/backup_watch.sh --test`.

    install -D -m 755 deploy/pgbackrest/backup_watch.sh ~/.local/lib/paperboat/backup_watch.sh
    cp deploy/pgbackrest/paperboat-backup-watch.* ~/.config/systemd/user/
    systemctl --user daemon-reload && systemctl --user enable --now paperboat-backup-watch.timer

## Status

    sudo -u postgres pgbackrest --stanza=paperboat info
    sudo -u postgres pgbackrest --stanza=paperboat check
    sudo -u postgres psql -c 'select * from pg_stat_archiver'

## Restore
Never restore into the live data directory while production runs.

Test restore to a scratch directory on the database host (different port, archiving off):

    install -d -o postgres -g postgres -m 700 /var/lib/postgresql/restoretest
    sudo -u postgres pgbackrest --stanza=paperboat --pg1-path=/var/lib/postgresql/restoretest \
      --type=time --target='<YYYY-MM-DD HH:MM:SS+00>' --target-action=pause --archive-mode=off restore
    sudo -u postgres touch /var/lib/postgresql/restoretest/postgresql.conf   # Debian keeps config in /etc
    sudo -u postgres /usr/lib/postgresql/17/bin/pg_ctl -D /var/lib/postgresql/restoretest -l /tmp/restoretest.log -w \
      -o "-p 5499 -c listen_addresses='' -c unix_socket_directories=/tmp -c archive_mode=off \
          -c hba_file=/etc/postgresql/17/main/pg_hba.conf -c ident_file=/etc/postgresql/17/main/pg_ident.conf" start
    sudo -u postgres psql -h /tmp -p 5499 -d paperboat -c 'select count(*) from paperboat.audit_events'
    sudo -u postgres /usr/lib/postgresql/17/bin/pg_ctl -D /var/lib/postgresql/restoretest stop -m fast
    rm -rf /var/lib/postgresql/restoretest /tmp/restoretest.log

Disaster restore on a fresh host: install postgresql-17 and pgbackrest from PGDG, place pgbackrest.conf (rendered
with the saved passphrase), the SFTP key and known_hosts for postgres, stop Postgres, empty the data directory, then
`sudo -u postgres pgbackrest --stanza=paperboat --delta restore` (add `--type=time --target=...` for a point in time)
and start Postgres.
