# Database backups (pgBackRest)

Production Postgres has one backup: **pgBackRest**, driven by one script, [backup.sh](../../helper/internal/database/backup.sh), installed on the database
host as `paperboat-backup` and run there by hand as root. WAL archiving plus a weekly full and daily differential backup to an
off-site SFTP repository (a Hetzner Storage Box sub-account), encrypted with aes-256-cbc. Restores to any second in the
last ~4 weeks. The schedule is cron, as in the pgBackRest user guide ("Schedule a Backup"); restores follow its
"Point-in-Time Recovery" example. Monitoring is separate ops tooling and not part of this folder.

## Configuration (outside the checkout)
An env file on the operator machine, mode 600, `KEY=VALUE` lines (read by `setup` on stdin, never sourced):

    PG_VERSION=17
    repo1-type=sftp
    repo1-path=/home            # the sub-account home inside its SFTP chroot; "/" is not writable
    repo1-sftp-host=<sub-account>.your-storagebox.de
    repo1-sftp-host-port=23
    repo1-sftp-host-user=<sub-account>
    repo1-sftp-private-key-file=/var/lib/postgresql/.ssh/storagebox_ed25519
    repo1-sftp-host-key-check-type=strict
    repo1-sftp-known-host=/var/lib/postgresql/.ssh/known_hosts
    repo1-sftp-host-key-hash-type=sha256
    PASSPHRASE=<openssl rand -base64 48>

Keep the passphrase in the operator password store too: it lives only there and in `/etc/pgbackrest/pgbackrest.conf`
(640 root:postgres) on the database host, and without it every backup is unreadable.

Before `setup`, on the database host: postgres holds the SFTP key `~postgres/.ssh/storagebox_ed25519`, its public half
is installed on the sub-account, and the repo host key is in `~postgres/.ssh/known_hosts`
(`sudo -u postgres ssh-keyscan -p 23 <host> >> ~postgres/.ssh/known_hosts`; checked strictly).

## Commands (on the database host, as root)

    scp helper/internal/database/backup.sh root@<db>:/usr/local/sbin/paperboat-backup   # from a checkout; again after a change
    ssh root@<db> paperboat-backup setup < <env file>
    paperboat-backup backup full|diff
    paperboat-backup verify
    paperboat-backup restore-test ['YYYY-MM-DD HH:MM:SS']
    paperboat-backup restore 'YYYY-MM-DD HH:MM:SS'|latest

**setup** installs pgbackrest (PGDG apt) and cron, writes the config (stanza `paperboat`, 4 fulls kept with all WAL between, zstd,
process-max=2, async archive-push spooled in `/var/spool/pgbackrest`), sets `archive_mode`, `archive_command` and
`archive_timeout=60`, `wal_compression=zstd` and `checkpoint_timeout=15min` (less WAL to archive), writes
`/etc/cron.d/paperboat-backup`, then `stanza-create` and `check`. `archive_mode` needs one Postgres restart: setup stops and says so; restart, run it again. Rerunning it is safe. Then take the first full backup.

**Schedule** (`/etc/cron.d/paperboat-backup`, host time = UTC; output in `/var/log/pgbackrest/paperboat-backup.log`,
pgBackRest's own logs next to it): full Sun 01:00, diff Mon-Sat 01:00, verify Wed 04:00, restore-test the 1st 05:00.

**verify** reads every backup and WAL file in the repository and checks its checksum.

**restore-test** proves a restore from the off-site repository without touching the live cluster or moving a secret
(it uses this host's own config and SFTP key): it restores into `/var/lib/postgresql/restoretest`, starts that copy
socket-only on port 5499 with archiving off, waits for the promote, runs the issuer epoch on it, and deletes it on every
exit. With no time it restores to now and requires the live table count and migration and a users count within 1%:
`restore-test: PASS`. With a time it prints what that point holds. It refuses unless the disk keeps max(4 GiB, 15%) free
on top of a copy the size of the live data directory.

## Alerts
`deploy/backup_check.py` (deploy/README.md, "What our own hosts report") runs on the database host every 5 minutes and tells the status
Worker about WAL archiving (archive-push failing or no WAL archived for 60 minutes), `pg_wal` growth and backup freshness. There is
no per-unit failure check: a backup that fails shows as a stale newest backup.

Status by hand: `sudo -u postgres pgbackrest --stanza=paperboat info` (and `check`),
`sudo -u postgres psql -c 'select * from pg_stat_archiver'`.

## Restore
**The restore point.** `pbh update --server-image` prints `Restore point (UTC, before the first migration): <time>` before
its first migration, and `deploy/release.py`'s restore advice repeats it as `paperboat-backup restore '<YYYY-MM-DD HH:MM:SS>'`.
Any other second in the window works the same way; `latest` restores to the end of the archived WAL.

1. **Check the point first** (changes nothing live): `paperboat-backup restore-test '<YYYY-MM-DD HH:MM:SS>'`.
2. **Stop every writer**: on the server host `sudo systemctl stop paperboat-selfhost` and every
   `paperboat-pbh-*-server-*` container. `restore` refuses while any client is connected.
3. **Restore**: `paperboat-backup restore '<YYYY-MM-DD HH:MM:SS>'`. It forces a commit and `pgbackrest check` (all live
   WAL is in the repository, so the state it replaces stays restorable), stops Postgres, runs
   `pgbackrest --delta --type=time --target=... --target-action=promote restore`, starts Postgres, waits until replay
   promotes on a new timeline, runs the issuer epoch, and prints tables, migration and users.
4. **Start the server whose schema that is** (after a red upgrade, the previous one pbh kept:
   `sudo systemctl start paperboat-selfhost`; deploy/README.md), then `paperboat-backup backup full`.

**The issuer epoch** (in backup.sh; PLAN 3b point 7). The restore rolled back the generations that machines, relays and
hosts hold; without it they refuse the restored server's peer configurations, relay grants and managed-SSH CA sets as
stale, and are not woken for its changes, until the counters climb back. With it they take them as newer on their next
refresh.

**Disaster restore on a fresh host**: install postgresql-17 from PGDG, place the SFTP key and known_hosts for postgres,
copy the script, run `setup` (it writes the config and stops at the restart note), then
`pg_ctlcluster 17 main stop && paperboat-backup restore latest` (or a time), run `setup` again, and point the server's
DSN at the new host.

**What a restore does to what the server issued after the point.** Sessions, CLI and API tokens, device codes,
pairing and enrolment tokens, inspector credentials and endpoint certificates are checked against their database row,
so the ones issued after the point are refused: those users sign in again, and machines paired after the point pair
again. So does a machine whose first peer registration, peer key rotation or first managed-SSH CA fetch came after
the point: its local state is ahead of the restored rows. ENV vault heads are signed by the clients, so the epoch
cannot raise them; a vault changed after the point is not handled here. Signed credentials outlive the restore only
until they expire (operation credentials 5 min; machine control 1 h, and still checked against the restored machine
row) or until the next refresh replaces them (peer configurations, relay grants and CA sets, above the old ones after
the epoch). What was revoked or removed after the point (machines, members, keys, sessions) is back: do it again.

## Host checklist (once, on the operator's go)
1. The backup checks (`deploy/backup_check.py`, Alerts above) are live and proven first, so the old units are not removed
   while nothing watches the backups. Then, on the database host, remove what the earlier setup installed:

        systemctl disable --now pgbackrest-full.timer pgbackrest-diff.timer pgbackrest-verify.timer paperboat-restore-test.timer
        rm -f /etc/systemd/system/pgbackrest-backup@.service /etc/systemd/system/pgbackrest-*.timer \
          /etc/systemd/system/pgbackrest-verify.service /etc/systemd/system/paperboat-restore-test.* \
          /usr/local/sbin/paperboat-restore-test /usr/local/share/paperboat/issuer-epoch.sql
        systemctl daemon-reload

   and on the canary host: `systemctl --user disable --now paperboat-backup-watch.timer`, then remove
   `~/.config/systemd/user/paperboat-backup-watch.*` and `~/.local/lib/paperboat/backup_watch.sh`.
2. Copy the script and run `setup` (Commands). Postgres is not restarted (archive_mode is already on).
3. `paperboat-backup verify && paperboat-backup restore-test` both succeed, the last line is `restore-test: PASS`. Record it
   in CHECKLIST.md S1-12.
4. Only after step 3, remove the old daily pg_dump on the database host, if it is still there:

        systemctl disable --now paperboat-backup.timer
        rm -f /etc/systemd/system/paperboat-backup.service /etc/systemd/system/paperboat-backup.timer \
          /usr/local/sbin/paperboat-backup-database /usr/local/sbin/paperboat-verify-backup /usr/local/sbin/paperboat-restore-database
        systemctl daemon-reload
        rm -f /var/backups/paperboat/database-*.dump && rmdir /var/backups/paperboat   # rmdir stops on anything else

5. The release config (`~/.config/paperboat-release/release.json`): `"pgbackrest": "sudo -n -u postgres pgbackrest --stanza=paperboat"`
   (deploy/release.example.json).
