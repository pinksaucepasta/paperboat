#!/usr/bin/env python3
"""What our own server, database and console host say about themselves, posted to the status Worker (status/README.md "Problems").

Runs as the service paperboat-host-report on each of the three (deploy/host-report-install.sh): every minute the use of its disks,
memory, CPU and open files in percent; on the database host also its backups, every five minutes (backup_check.py). It only sends:
nothing on the host changes, and what counts as a problem is decided in one place, status/lib/problems.ts.
Environment: STATUS_URL (the Worker's origin), HOST_NAME (server, db or console) and KEY_FILE (this host's own key, which can
write this host's row and nothing else). deploy/gated-deploy.py posts how a deploy ended with the same function."""
import hashlib
import hmac
import json
import math
import os
import subprocess
import sys
import time
import urllib.error
import urllib.parse
import urllib.request
from pathlib import Path

BACKUPS_EVERY = 5  # minutes


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args, **kwargs):
        return None


def post(url, key_file, name, fields):
    """Raises RuntimeError with what went wrong; the key never leaves this process."""
    parts = urllib.parse.urlsplit(url)
    if parts.scheme != "https" or not parts.hostname or "@" in parts.netloc or parts.path not in ("", "/") or parts.query or parts.fragment:
        raise RuntimeError("the status address must be a bare https:// origin")
    key = Path(key_file).read_text().strip()
    if len(key) < 32:
        raise RuntimeError(f"{key_file} must hold a key of 32 characters or more")
    ts = int(time.time() * 1000)
    body = json.dumps({"host": name, "ts": ts, **fields})
    signature = hmac.new(key.encode(), f"{name}\n{ts}\n{body}".encode(), hashlib.sha256).hexdigest()
    request = urllib.request.Request(url.rstrip("/") + "/api/report", method="POST", data=body.encode(), headers={
        "content-type": "application/json", "x-status-signature": signature,
        "user-agent": "paperboat-host-report/1"})  # Cloudflare refuses the default Python agent (error 1010)
    try:
        with urllib.request.build_opener(NoRedirect()).open(request, timeout=10) as response:
            status = response.status
    except urllib.error.HTTPError as error:
        status = error.code
    except OSError as error:
        raise RuntimeError(f"the status Worker did not answer: {error}") from None
    if status != 200:
        raise RuntimeError(f"the status Worker refused the report (HTTP {status})")


def report_deploy(cfg, result, what, reason=""):
    """Tell the Problems page how a deploy ended: kept, rolled_back, not_rolled_back or held (release.json "status"). A report that
    does not arrive is said and never changes the deploy's own result."""
    try:
        status = cfg["status"]
        post(status["url"], Path(status["key_file"]).expanduser(), "deploy", {"deploy": {"result": result, "what": what[:200], "reason": reason[:300]}})
    except KeyError as missing:
        print(f"the Problems page was not told: release.json has no {missing} (deploy/release.example.json)", file=sys.stderr)
    except (RuntimeError, OSError) as error:
        print(f"the Problems page was not told: {error}", file=sys.stderr)


def percent(part, whole):
    return math.ceil(100 * part / whole) if whole > 0 else 0


def cpu_percent(before, now):
    """Busy share between two (all, idle) readings; None when there is nothing to compare."""
    if before is None:
        return None
    total, idle = now[0] - before[0], now[1] - before[1]
    return percent(total - idle, total) if total > 0 and 0 <= idle <= total else None


def mounts(mountinfo):
    """Each disk once, at its shortest path, so bind mounts do not count again (as shared/nodemetrics/host.go does it for the nodes)."""
    found = {}
    for line in mountinfo.splitlines():
        left, _, right = line.partition(" - ")
        mount, (kind, device) = left.split()[4], right.split()[:2]
        if device.startswith("/dev/") and not device.startswith("/dev/loop") and kind not in ("vfat", "squashfs") \
                and len(mount) < len(found.get(device, mount + "/")):
            found[device] = mount
    return list(found.values())


def usage(before):
    """(use in percent, CPU reading for the next call)."""
    ticks = [int(n) for n in Path("/proc/stat").read_text().split("\n", 1)[0].split()[1:9]]  # guest time is already in user and nice
    cpu = (sum(ticks), ticks[3] + ticks[4])
    memory = {line.split(":")[0]: int(line.split()[1]) for line in Path("/proc/meminfo").read_text().splitlines()}
    files, _, most = (int(n) for n in Path("/proc/sys/fs/file-nr").read_text().split())
    disks = {}
    for mount in mounts(Path("/proc/self/mountinfo").read_text()):
        try:
            fs = os.statvfs(mount)
        except OSError:
            continue  # a mount that hangs dead says nothing about the disks
        used = fs.f_blocks - fs.f_bfree
        disks[mount] = percent(used, used + fs.f_bavail)  # as df counts it: without the blocks kept for root
    out = {"memory": percent(memory["MemTotal"] - memory["MemAvailable"], memory["MemTotal"]), "files": percent(files, most), "disks": disks}
    busy = cpu_percent(before, cpu)
    return (out if busy is None else {**out, "cpu": busy}), cpu


def backups(before):
    """(what the Worker keeps, counters for the next call)."""
    import backup_check
    now = backup_check.sample()
    return {"last": max((b["stop"] for b in now["backups"]), default=None), "problems": backup_check.problems(now, before)}, now


def main():
    url, name, key_file = (os.environ[k] for k in ("STATUS_URL", "HOST_NAME", "KEY_FILE"))
    cpu, counters, minute = None, {}, 0
    while True:
        try:
            now, cpu = usage(cpu)
            fields = {"usage": now}
            if name == "db" and minute % BACKUPS_EVERY == 0:
                try:
                    fields["backup"], counters = backups(counters)
                except (OSError, subprocess.SubprocessError, ValueError, KeyError) as error:
                    print(f"backups could not be checked: {type(error).__name__}", file=sys.stderr)  # the Worker calls a missing check a problem
            post(url, key_file, name, fields)
        except (RuntimeError, OSError, subprocess.SubprocessError, ValueError, KeyError) as error:
            print(f"no report this minute: {error}", file=sys.stderr)
        minute += 1
        time.sleep(60 - time.time() % 60)


if __name__ == "__main__":
    main()
