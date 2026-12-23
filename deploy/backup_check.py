#!/usr/bin/env python3
"""Database backup checks, run on the database host every five minutes by host_report.py, which posts them to the status Worker:
  backup_archiver  WAL archiving: pg_stat_archiver shows archive-push failing (last_failed_time newer than last_archived_time),
                   failed_count grew by LIMITS["failed_growth"] since the last check, or nothing was archived for LIMITS["archive_stale"]
  backup_wal       pg_wal is more than LIMITS["wal_fraction"] of its filesystem: a failing archive fills the disk and stops Postgres
  backup_fresh     `pgbackrest info` is unhealthy, or the newest backup (full or diff) or newest full is older than the schedule allows
It runs as a dedicated unix user with a same-named Postgres role that only has pg_monitor, and sudo for exactly the `pgbackrest
info` command (host-report-install.sh). Only its findings leave the host: never the pgBackRest config, passphrase or SFTP key."""
import json
import os
import subprocess
import time
from datetime import datetime, timezone
from pathlib import Path

STANZA = "paperboat"
# The one place for every threshold. Schedule (deploy/pgbackrest): WAL archive_timeout 60 s, full Sunday 01:00, diff Monday-Saturday 01:00.
LIMITS = {
    "archive_stale": 60 * 60,  # archive_timeout forces a switch only after a write: an hour of silence on a database the server writes to is a dead archive; an idle one makes no WAL to fill the disk
    "failed_growth": 3,  # archive-push retries within seconds, so a real outage adds many failures per check; one blip adds one and heals
    "wal_fraction": 0.20,  # of the pg_wal filesystem; a healthy archive keeps pg_wal near max_wal_size, a dead one grows without bound. A disk full of data is the Worker's own rule
    "backup_age": 30 * 3600,  # newest full or diff: daily, plus 6 h for a long run and a late cron
    "full_age": 8 * 86400,  # newest full: weekly, plus a day
}

SQL = """select json_build_object('failed_count', failed_count,
  'last_failed', extract(epoch from last_failed_time), 'last_archived', extract(epoch from last_archived_time),
  'stats_reset', extract(epoch from stats_reset), 'data_dir', current_setting('data_directory'),
  'wal_bytes', (select coalesce(sum(size), 0) from pg_ls_waldir())) from pg_stat_archiver"""


def sample():
    """Numbers and timestamps only."""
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
