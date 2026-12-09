"""Server, edge and relay logs for the seconds of a failed cell, through the read-only rehearsal tool. A stream the
tool could not read is said so, in the cell's log, its notes and window.txt: an empty file must not look like a quiet
node."""
import os
from pathlib import Path
import subprocess
import tempfile
import time

from e2e.core import verdict as V
from e2e.fixtures import build

TOOL = Path.home() / 'bin' / 'pb-rehearsal-ro'
EDGES = ('eu-1', 'us-west-1', 'anvit')  # the EU, US and India nodes that serve the rehearsal, by the tool's names
# bytes kept per stream, the newest ones. The server writes about 0.4 MB a minute across its containers, so a long cell's
# window is tens of MB: 3 MB once kept only the last 8 minutes of a 18-minute failure.
LIMIT = 32_000_000
PAD = 15  # seconds either side of the cell


def stamp(seconds):
    return time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime(seconds))


def unread(code, out, err):
    """Why this answer holds no logs, or None. The tool pipes what it reads through its redaction, so it can exit 0
    having refused (only stderr says so) or having failed to reach the node (ssh's own lines are all it prints)."""
    lines = [line for line in out.decode(errors='replace').splitlines() if line.strip()]
    said = err.decode(errors='replace').strip().splitlines()
    if code:
        return f'exit {code}: {(said or lines or [""])[-1]}'
    if not lines and said:
        return said[-1]
    if lines and all(line.startswith('ssh: ') for line in lines):
        return lines[-1]
    return None


def cut_note(data):
    """What is missing from a stream longer than LIMIT, or None."""
    if len(data) <= LIMIT:
        return None
    kept = data[-LIMIT:].split(b'\n', 2)
    first = kept[1].split()[:1] if len(kept) > 1 else []
    return (f'only the newest {LIMIT} of {len(data)} bytes kept'
            + (f', from {first[0].decode(errors="replace")[:40]}' if first else ''))


def _fetch(path, arguments, environment=None):
    """Write the stream to `path`; -> (why it is not there, what was cut from its start), each None when it is whole."""
    try:
        done = subprocess.run([str(TOOL), *arguments], capture_output=True, timeout=120, check=False,
                              stdin=subprocess.DEVNULL, env=dict(os.environ, **(environment or {})))
        problem = unread(done.returncode, done.stdout, done.stderr)
        data = done.stdout + (b'\n--- stderr ---\n' + done.stderr[-4000:] if problem else b'')
    except (OSError, subprocess.TimeoutExpired) as error:
        problem = f'{type(error).__name__}: {error}'
        data = problem.encode()
    path.write_bytes(data[-LIMIT:])
    return problem, cut_note(data)


def server_text(since, until):
    """(the server log of that window, why it could not be read or None): for a check that counts lines in it."""
    with tempfile.TemporaryDirectory(prefix='pbe2e-serverlog-') as directory:
        path = Path(directory) / 'server.log'
        problem, _ = _fetch(path, ['server-logs', stamp(since - PAD), stamp(until + PAD)])
        return ('' if problem else path.read_text(errors='replace')), problem


def collect(t, directory, since, until, key=''):
    """`key` tells a second collection of one cell apart in its notes."""
    window = [stamp(since - PAD), stamp(until + PAD)]
    if not TOOL.is_file():
        said = f'{TOOL} is not on this controller; window {window}'
        (directory / 'server-logs.txt').write_text(f'NOT COLLECTED: {said}\n')
        t.note('logs_not_collected' + key, said)
        return
    streams = [('server.log', ['server-logs', *window], None)]
    for edge in EDGES:
        streams += [(f'edge-{edge}.log', ['edge-logs', edge, *window], None),
                    (f'relay-{edge}.log', ['edge-logs', edge, *window], {'RELAY': '1'})]
    missing, short = [], []
    try:
        where = build.tracker()
    except V.SetupError:
        where = None
    if where:  # the tracker the build under test reports to, not a fixed one (G-47: releases report to sentry.io)
        streams.append(('tracker-events.json', ['tracker-events', *where, *window], None))
    else:
        missing.append('tracker-events.json: the build under test names no error tracker (no manifest or no DSN)')
    for name, arguments, environment in streams:
        problem, cut = _fetch(directory / name, arguments, environment)
        if problem:
            missing.append(t.redact(f'{name}: {problem}'[:200]))
        if cut:
            short.append(f'{name}: {cut}')
    if short:
        t.log('LOGS CUT SHORT: ' + '; '.join(short))
        t.note('logs_cut_short' + key, '; '.join(short))
    if missing:
        t.log('LOGS NOT COLLECTED: ' + '; '.join(missing))
        t.note('logs_not_collected' + key, '; '.join(missing))
    (directory / 'window.txt').write_text(f'{window[0]} .. {window[1]}\nsupport refs: {" ".join(t.support_refs)}\n'
                                          'tracker-events.json: the error tracker the build reports to, this window; '
                                          'search each support ref there\n'
                                          + ''.join(f'NOT COLLECTED {line}\n' for line in missing)
                                          + ''.join(f'CUT SHORT {line}\n' for line in short))
