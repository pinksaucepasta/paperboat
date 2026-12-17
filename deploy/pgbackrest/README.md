# Database backups (pgBackRest)

Production Postgres has one backup: **pgBackRest** (this folder). WAL archiving plus a weekly full and daily differential
backup to an off-site SFTP repository (a Hetzner Storage Box sub-account), encrypted with aes-256-cbc. Restores to any
second in the last ~4 weeks. Nothing else backs up the database.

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

Installs pgbackrest from the PGDG apt repo, renders `pgbackrest.conf.template`, installs the systemd units and
`restore-test.sh` as `/usr/local/sbin/paperboat-restore-test` and `issuer-epoch.sql` (Restore step 5) in
`/usr/local/share/paperboat/`, sets `archive_mode=on`, `archive_command`,
`archive_timeout=60` with ALTER SYSTEM, then `stanza-create` and `check`. `archive_mode` needs one Postgres restart; the
script stops and says so, rerun it after the restart. Then start the first full backup:
`systemctl start --no-block pgbackrest-backup@full.service`. Rerunning it later (new template or units) is safe.

Settings: stanza `paperboat`, 4 fulls kept (~4 weeks, ~0.7 GB per full at 5 GB of data) with all WAL between, zstd,
process-max=2, async archive-push (spool `/var/spool/pgbackrest`, keep it). Logs in `/var/log/pgbackrest/`.

## Timers (database host)
- `pgbackrest-full.timer`: Sun 01:00 UTC -> `pgbackrest-backup@full.service`
- `pgbackrest-diff.timer`: Mon-Sat 01:00 UTC -> `pgbackrest-backup@diff.service`
- `pgbackrest-verify.timer`: Wed 04:00 UTC -> `pgbackrest-verify.service` (`pgbackrest verify`: every backup and WAL file
  in the repository is readable and its checksum matches)
- `paperboat-restore-test.timer`: the 1st of each month 05:00 UTC -> `paperboat-restore-test.service` (below)

## Alerts
**Moving to `tools/probe/backup_check.py`** (deploy/README.md, "Database backup checks"): archiving health, `pg_wal` size and backup
freshness from the canary host, read-only. It must be live and proven before the old timers and `backup_watch.sh` below are removed;
it does not replace the unit-failure checks until then.

`paperboat-backup-watch.timer` + `.service`: user units on the canary host (next to `paperboat-canary.timer`), every
5 minutes. `backup_watch.sh` connects to `BACKUP_DB_HOST` (set in `paperboat-canary.env`) and reports a failed backup,
verify or restore-test unit, a failing archive-push (`pg_stat_archiver`), no WAL archived for 60 minutes, or a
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

## Restore test
`paperboat-restore-test` (`restore-test.sh`, as postgres, on the database host) proves a restore from the off-site
repository: it notes the live table count, newest applied migration and `paperboat.users` row count, takes the current
time as the target, makes sure the WAL up to it is archived (`pgbackrest check`), restores that point in time into
`/var/lib/postgresql/restoretest`, starts it socket-only on port 5499 with archiving off, waits until it has replayed to
the target and promoted, then requires the same table count and migration and a users count within 1% of live. It stops
and deletes the copy on every exit (a killed run's leftovers are removed by the next). Secrets do not move: it uses the
host's own pgbackrest.conf and SFTP key. It refuses unless the disk keeps max(4 GiB, 15%) free on top of a copy the size
of the live data directory (5 GB of data on a 38 GB disk fits). Monthly by its timer; by hand:

    systemctl start paperboat-restore-test && journalctl -u paperboat-restore-test -n 20   # "restore-test: PASS"

## Restore
Never restore into the live data directory while a server writes to it.

**The restore point.** `pbh update --server-image` prints `Restore point (UTC, before the first migration): <time>` before
its first migration, and `deploy/release.py`'s restore advice repeats it as `<YYYY-MM-DD HH:MM:SS>`: that time is the target. Any other time
in the window works the same way. A named point (`select pg_create_restore_point('<name>')` on the live database) is
restored with `--type=name --target=<name>` instead of the time options below; no `--type` restores to the end of the
archived WAL.

1. **Check the point first** (changes nothing live): `sudo -u postgres paperboat-restore-test '<YYYY-MM-DD HH:MM:SS>'`
   restores that UTC time into the scratch directory and prints its table count, migration and users, then deletes it.
2. **Stop every writer**: on the server host `sudo systemctl stop paperboat-selfhost` and stop every
   `paperboat-pbh-*-server-*` container. Then `sudo -u postgres pgbackrest --stanza=paperboat check`: it switches WAL and waits
   until everything written so far is in the repository (replay needs a commit after the target there).
3. **Restore** on the database host. Keep the current cluster when the disk has room for a second copy:

        systemctl stop postgresql@17-main
        mv /var/lib/postgresql/17/main /var/lib/postgresql/17/main.before-restore      # no room: skip, add --delta below
        install -d -o postgres -g postgres -m 700 /var/lib/postgresql/17/main
        sudo -u postgres pgbackrest --stanza=paperboat --type=time --target='<YYYY-MM-DD HH:MM:SS>+00' \
          --target-action=promote restore
        systemctl start postgresql@17-main   # replays WAL to the target, then promotes on a new timeline;
                                             # progress in /var/log/postgresql/postgresql-17-main.log

4. **Check**: wait until `sudo -u postgres psql -d paperboat -Atc 'select pg_is_in_recovery()'` is `f` (it can return
   `t` while replay runs);
   `select max(version_id) from paperboat.goose_db_version where is_applied` is the migration you expect;
   `sudo -u postgres pgbackrest --stanza=paperboat check` passes (archiving goes on, on the new timeline).
5. **Raise the issuer epoch**, before any server starts:
   `sudo -u postgres psql -X -v ON_ERROR_STOP=1 -d paperboat -f /usr/local/share/paperboat/issuer-epoch.sql`
   (prints `issuer epoch raised to <n>`). The restore rolled back the generations that machines, relays and hosts
   hold; without this they refuse the restored server's peer configurations, relay grants and managed-SSH CA sets as
   stale, and are not woken for its changes, until the counters climb back. With it they take them as newer on their next refresh (PLAN 3b point 7).
   Then take a full backup: `systemctl start --no-block pgbackrest-backup@full.service`.
6. **Swap the server in**: start the server whose schema that is (after a red upgrade, the previous one pbh kept:
   `sudo systemctl start paperboat-selfhost`; deploy/README.md). Remove `main.before-restore` once it serves.

**Disaster restore on a fresh host**: install postgresql-17 and pgbackrest from PGDG, place pgbackrest.conf (rendered
from the template with the saved passphrase), the SFTP key and known_hosts for postgres, stop Postgres, empty the data
directory, then `sudo -u postgres pgbackrest --stanza=paperboat restore` (the newest data: no `--type`, `--target` or
`--target-action`; a point in time: step 3's options) and start Postgres. Run step 5 there (`-f` the file from a
checkout until setup.sh has run on that host), then point the server's DSN at the new host.

**What a restore does to what the server issued after the point.** Sessions, CLI and API tokens, device codes,
pairing and enrolment tokens, inspector credentials and endpoint certificates are checked against their database row,
so the ones issued after the point are refused: those users sign in again, and machines paired after the point pair
again. So does a machine whose first peer registration, peer key rotation or first managed-SSH CA fetch came after
the point: its local state is ahead of the restored rows. ENV vault heads are signed by the clients, so the epoch
cannot raise them; a vault changed after the point is not handled here. Signed credentials outlive the restore only until they expire (operation credentials 5 min; machine control
1 h, and still checked against the restored machine row) or until the next refresh replaces them (peer configurations, relay grants
and CA sets, above the old ones after step 5). What was revoked or removed after the point (machines, members, keys,
sessions) is back: do it again.

## Host checklist: pgBackRest only (once, on the operator's go)
From an operator checkout of the commit that added this section:

1. `deploy/pgbackrest/setup.sh <env file>`: renders the config with 4 fulls kept, installs
   `/usr/local/sbin/paperboat-restore-test` and the verify and restore-test units, enables their timers. Postgres is
   not restarted (archive_mode is already on).
2. On the database host: `systemctl start pgbackrest-verify && systemctl start paperboat-restore-test`, both succeed,
   `journalctl -u paperboat-restore-test -n 5` ends with `restore-test: PASS`. Record it in CHECKLIST.md S1-12.
3. Only after step 2 is green, remove the old daily pg_dump on the database host:

        systemctl disable --now paperboat-backup.timer
        rm -f /etc/systemd/system/paperboat-backup.service /etc/systemd/system/paperboat-backup.timer
        systemctl daemon-reload && systemctl reset-failed paperboat-backup.service paperboat-backup.timer 2>/dev/null
        rm -f /usr/local/sbin/paperboat-backup-database /usr/local/sbin/paperboat-verify-backup \
          /usr/local/sbin/paperboat-restore-database
        rm -f /var/backups/paperboat/database-*.dump && rmdir /var/backups/paperboat   # rmdir stops on anything else
        systemctl list-unit-files 'paperboat-backup*'; ls /usr/local/sbin   # nothing of the above is left

4. On the canary host: install `backup_watch.sh` again (Alerts above); it now also watches the verify and restore test.
5. The release config (`~/.config/paperboat-release/release.json`): drop `backup` and `verify_backup`, add
   `"pgbackrest": "sudo -n -u postgres pgbackrest --stanza=paperboat"` (deploy/release.example.json).
