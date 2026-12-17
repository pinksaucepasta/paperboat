#!/usr/bin/env python3
"""Database backup checks (ops tooling, run by paperboat-backup-check.timer on the canary host every 5 minutes).

Replaces what deploy/pgbackrest/backup_watch.sh alerted on, without a script on the database host. It reads the host over ssh
(BACKUP_CHECK_HOST, in ~/.config/paperboat-canary.env; not the old watcher's BACKUP_DB_HOST, so both can run side by side), shipping this file's own source on stdin as host_resources.py does, and checks:
  backup_archiver  WAL archiving: pg_stat_archiver shows archive-push failing (last_failed_time newer than last_archived_time),
                   failed_count grew by LIMITS["failed_growth"] since the last check, or nothing was archived for LIMITS["archive_stale"]
  backup_wal       pg_wal is more than LIMITS["wal_fraction"] of its filesystem: a failing archive fills the disk and stops Postgres
  backup_fresh     `pgbackrest info` is unhealthy, or the newest backup (full or diff) or newest full is older than the schedule allows
  backup_check     the host could not be read for LIMITS["unreachable_after"] checks in a row
A change goes once to the canary channel through canary.send_alert (alerts.log, the status Worker, CANARY_ALERT_THREAD), "STILL RED"
every LIMITS["remind"] while it stays red, one RECOVERED line when it clears.
On the database host the check runs as a dedicated unix user with a same-named Postgres role that only has pg_monitor, and sudo for
exactly the `pgbackrest info` command (deploy/README.md, "Database backup checks"). It sends back numbers and timestamps only: the
pgBackRest config, passphrase and SFTP key never leave the host, and nothing is written there."""
import json
import os
import subprocess
import sys
import time
from datetime import datetime, timezone
from pathlib import Path

STANZA = "paperboat"
# The one place for every threshold. Schedule (deploy/pgbackrest): WAL archive_timeout 60 s, full Sunday 01:00, diff Monday-Saturday 01:00.
LIMITS = {
    "archive_stale": 60 * 60,  # archive_timeout forces a switch only after a write: an hour of silence on a database the server writes to is a dead archive; an idle one makes no WAL to fill the disk
    "failed_growth": 3,  # archive-push retries within seconds, so a real outage adds many failures per check; one blip adds one and heals
    "wal_fraction": 0.20,  # of the pg_wal filesystem; a healthy archive keeps pg_wal near max_wal_size, a dead one grows without bound. A disk already full of data is host_resources.py's (90% critical)
    "backup_age": 30 * 3600,  # newest full or diff: daily, plus 6 h for a long run and a late cron
    "full_age": 8 * 86400,  # newest full: weekly, plus a day
    "remind": 6 * 3600,  # like canary.py REMIND_EVERY
    "unreachable_after": 3,  # like host_resources.py UNREACHABLE_AFTER: one ssh blip stays quiet
}

SQL = """select json_build_object('failed_count', failed_count,
  'last_failed', extract(epoch from last_failed_time), 'last_archived', extract(epoch from last_archived_time),
  'stats_reset', extract(epoch from stats_reset), 'data_dir', current_setting('data_directory'),
  'wal_bytes', (select coalesce(sum(size), 0) from pg_ls_waldir())) from pg_stat_archiver"""


def sample():
    """Runs on the database host: numbers and timestamps only."""
    row = json.loads(subprocess.run(["psql", "-X", "-Atq", "-v", "ON_ERROR_STOP=1", "-d", "postgres", "-c", SQL],
                                    check=True, capture_output=True, text=True, timeout=20).stdout)
    try:  # a dead repository (Storage Box down, key expired) fails this; the archiver and pg_wal numbers must still get out
        info = json.loads(subprocess.run(["sudo", "-n", "-u", "postgres", "/usr/bin/pgbackrest", f"--stanza={STANZA}", "info", "--output=json"],
                                         check=True, capture_output=True, text=True, timeout=45).stdout)
        info = info[0] if info else {"status": {"code": 99, "message": "stanza not found"}}
    except (OSError, subprocess.SubprocessError, ValueError, KeyError):
        info = {"status": {"code": 98, "message": "pgbackrest info failed: repository unreachable or key rejected"}}
    path = Path(row.pop("data_dir"))
    while True:  # the data directory is private to postgres: measure the first parent this user can stat
        try:
            fs = os.statvfs(path)
            break
        except OSError:
            path = path.parent
    return {**row, "now": time.time(), "fs_bytes": fs.f_blocks * fs.f_frsize,
            "status": {"code": info["status"]["code"], "message": str(info["status"]["message"])[:100]},
            "backups": [{"type": b["type"], "stop": b["timestamp"]["stop"]} for b in info.get("backup", [])]}


def utc(epoch):
    return datetime.fromtimestamp(epoch, timezone.utc).strftime("%Y-%m-%d %H:%M:%SZ")


def age(seconds):
    return f"{seconds / 3600:.1f} h" if seconds >= 3600 else f"{seconds / 60:.0f} min"


def problems(s, old, limits=LIMITS):
    """{check: what is wrong} for one sample; old is the failed_count and stats_reset of the check before."""
    out = {}
    now, archived, failed = s["now"], s["last_archived"], s["last_failed"]
    wrong = []
    if archived is None:
        wrong.append("no WAL has been archived yet")
    elif now - archived > limits["archive_stale"]:
        wrong.append(f"last WAL archived {age(now - archived)} ago")
    if failed is not None and (archived is None or failed > archived):
        wrong.append(f"archive-push failing since {utc(failed)}")
    if old.get("failed_count") is not None and old.get("stats_reset") == s["stats_reset"] \
            and s["failed_count"] - old["failed_count"] >= limits["failed_growth"]:
        wrong.append(f"failed_count grew from {old['failed_count']} to {s['failed_count']}")
    if wrong:
        out["backup_archiver"] = "; ".join(wrong)
    if s["fs_bytes"] > 0 and s["wal_bytes"] > limits["wal_fraction"] * s["fs_bytes"]:
        out["backup_wal"] = f"pg_wal is {s['wal_bytes'] / 2**30:.1f} GiB, {100 * s['wal_bytes'] / s['fs_bytes']:.0f}% of its disk"
    fresh = []
    backups = s["backups"]
    if s["status"]["code"] != 0:
        fresh.append(f"pgbackrest info: {s['status']['message']}")
    elif not backups:
        fresh.append("no backup in the repository")
    else:
        newest = max(b["stop"] for b in backups)
        fulls = [b["stop"] for b in backups if b["type"] == "full"]
        if now - newest > limits["backup_age"]:
            fresh.append(f"newest backup is {age(now - newest)} old (daily schedule)")
        if not fulls:
            fresh.append("no full backup in the repository")
        elif now - max(fulls) > limits["full_age"]:
            fresh.append(f"newest full backup is {age(now - max(fulls))} old (weekly schedule)")
    if fresh:
        out["backup_fresh"] = "; ".join(fresh)
    return out


def advance(old, s, now, label, limits=LIMITS):
    """(new state, alert lines). s is None when the host could not be read. State: failed_count and stats_reset (the growth baseline),
    misses, and per red check when it was last said."""
    said = dict(old.get("said", {}))
    if s is None:
        misses = old.get("misses", 0) + 1
        found = {"backup_check": f"could not be read for {misses} checks in a row"} if misses >= limits["unreachable_after"] else None
        if found is None:  # a blip changes nothing: no new alert, no recovery
            return {**old, "misses": misses}, []
        found = {**{k: "" for k in said if k != "backup_check"}, **found}  # the others stay red, unreported, until it can be read
    else:
        misses, found = 0, problems(s, old, limits)
    lines = []
    for check, text in found.items():
        if check not in said:
            lines.append(f"canary RED: {check} ({label}): {text}")
            said[check] = now
        elif now - said[check] >= limits["remind"] and text:
            lines.append(f"canary STILL RED: {check} ({label}): {text}")
            said[check] = now
    for check in [c for c in said if c not in found]:
        lines.append(f"canary RECOVERED: {check} ({label})")
        del said[check]
    keep = {"failed_count": s["failed_count"], "stats_reset": s["stats_reset"]} if s else {k: old.get(k) for k in ("failed_count", "stats_reset")}
    return {**keep, "misses": misses, "said": said}, lines


def read_host(host, script):
    result = subprocess.run(["ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=5", "--", host, "python3", "-", "--sample"],
                            input=script, text=True, capture_output=True, check=True, timeout=90)
    return json.loads(result.stdout)


def main():
    sys.path.insert(0, str(Path(__file__).resolve().parent))
    from canary import STATE, now, record_lock, send_alert, write

    host = os.environ["BACKUP_CHECK_HOST"]
    STATE.mkdir(parents=True, exist_ok=True)
    path = STATE / "backup-check.json"
    try:
        old = json.loads(path.read_text())
    except (OSError, ValueError):
        old = {}
    try:
        s = read_host(host, Path(__file__).read_text())
    except (OSError, subprocess.SubprocessError, ValueError, KeyError):
        print("could not read the database host's backup state", file=sys.stderr)
        s = None
    state, lines = advance(old, s, time.time(), host.rsplit("@", 1)[-1])
    write(path, json.dumps(state) + "\n")
    if lines:
        with record_lock(), (STATE / "alerts.log").open("a") as log:
            log.write("".join(f"{now()} {line}\n" for line in lines))
        send_alert("\n".join(lines))
    return int(s is None)


if __name__ == "__main__":
    if sys.argv[1:] == ["--sample"]:
        print(json.dumps(sample()))
    else:
        sys.exit(main())
