"""Server, edge and relay logs for the seconds of a cell, through the operator's read-only log tool. A stream the tool
could not read is said so, in the cell's log, its notes and window.txt: an empty file must not look like a quiet
node.

Each cell keeps every line of its own window and nothing else. The window is [cell start - PAD, capture time + PAD]
seconds, inclusive at both ends (the stamps window.txt records and the tool is asked for); a line whose first
timestamp is inside it is kept, a line outside it is dropped, and no other dropping or capping happens: a line
without a timestamp inherits the previous line's, and a line before any timestamp is kept (its time is unknown, so
it cannot be shown to be outside). The kept text is redacted, then written gzipped as <name>.gz (the tool's window is only as exact as the log source's)."""
import calendar
import gzip
import os
from pathlib import Path
import re
import subprocess
import time

from e2e.core import verdict as V
from e2e.core import config
from e2e.fixtures import build

# a program of the server's operator that prints logs, and the names it knows the edge and relay nodes by (e2e/README.md)
TOOL = os.environ.get('E2E_SERVER_TOOL', '')
EDGES = tuple(name for name in os.environ.get('E2E_SERVER_EDGES', '').split(',') if name)
PAD = 15  # seconds either side of the cell: the window is [since - PAD, until + PAD], both ends inclusive

_TS_ISO = re.compile(rb'(\d{4})-(\d{2})-(\d{2})[T ](\d{2}):(\d{2}):(\d{2})(?:\.\d+)?(Z|[+-]\d{2}:?\d{2})?')
_TS_SLASH = re.compile(rb'(\d{4})/(\d{2})/(\d{2}) (\d{2}):(\d{2}):(\d{2})')


def stamp(seconds):
    return time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime(seconds))


def line_time(line):
    """The epoch second a log line is stamped with (its first timestamp), or None when it carries none."""
    found = [match for match in (_TS_ISO.search(line), _TS_SLASH.search(line)) if match]
    if not found:
        return None
    match = min(found, key=lambda candidate: candidate.start())
    try:
        year, month, day, hour, minute, second = (int(group) for group in match.groups()[:6])
        epoch = calendar.timegm((year, month, day, hour, minute, second, 0, 0, 0))
    except (ValueError, OverflowError):
        return None
    zone = match.group(7) if match.re is _TS_ISO else None
    if zone and zone != b'Z':
        sign = 1 if zone[:1] == b'+' else -1
        digits = zone[1:].replace(b':', b'')
        epoch -= sign * (int(digits[:2]) * 3600 + int(digits[2:]) * 60)
    return float(epoch)


def _redact_of(t):
    redact = getattr(t, 'redact', None)
    return redact if callable(redact) else None


def _redacted(t, text):
    redact = _redact_of(t)
    if redact is None:
        return text
    done = redact(text)
    return done if isinstance(done, str) else text


def prepare(data, since, until, redact=None):
    """(text to store, window bytes, kept bytes) for one stream: every line stamped in [since, until] (both ends
    inclusive; a line without a stamp inherits the previous line's, and one before any stamp is kept), redacted when
    a redactor is given. Nothing inside the window is dropped and nothing is capped, so a stream larger than memory
    in the tool's answer is held whole, as the capture itself was before."""
    lines = data.splitlines(True)
    kept, last = [], None
    for line in lines:
        stamped = line_time(line)
        if stamped is not None:
            last = stamped
        if last is None or since <= last <= until:
            kept.append(line)
    window_bytes = len(data)
    body = b''.join(kept)
    if redact is not None:
        done = redact(body.decode('utf-8', errors='replace'))
        if isinstance(done, str):
            body = done.encode()
    return body, window_bytes, len(body)


def read_log(path):
    """The text of a stored log whether it was written plain (<name>.log) or gzipped (<name>.log.gz)."""
    path = Path(path)
    if path.suffix == '.gz':
        return gzip.decompress(path.read_bytes()).decode('utf-8', errors='replace')
    return path.read_text(encoding='utf-8', errors='replace')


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


def _fetch_data(arguments, environment=None):
    """-> (why it is not there, the bytes the tool printed, whole). On a problem the bytes are the diagnostic lines."""
    try:
        done = subprocess.run([str(TOOL), *arguments], capture_output=True, timeout=120, check=False,
                              stdin=subprocess.DEVNULL, env=dict(os.environ, **(environment or {})))
        problem = unread(done.returncode, done.stdout, done.stderr)
        data = done.stdout + (b'\n--- stderr ---\n' + done.stderr[-4000:] if problem else b'')
    except (OSError, subprocess.TimeoutExpired) as error:
        problem = f'{type(error).__name__}: {error}'
        data = problem.encode()
    return problem, data


def server_text(since, until):
    """(the server log of that window, why it could not be read or None): for a check that counts lines in it.
    Every line in the window, uncapped: counting a machine's lines is the caller's filter, not this read's."""
    problem, data = _fetch_data(['server-logs', stamp(since - PAD), stamp(until + PAD)])
    if problem:
        return '', problem
    kept, _, _ = prepare(data, since - PAD, until + PAD)
    return kept.decode(errors='replace'), None


def collect(t, directory, since, until, key=''):
    """`key` tells a second collection of one cell apart in its notes. Writes <name>.log.gz per server, edge and
    relay stream (redacted, windowed, uncapped) and tracker-events.json plain as before: one JSON document for the
    window, with no line stamps to window by, read as JSON by a person searching a support ref in it."""
    window = [stamp(since - PAD), stamp(until + PAD)]
    if not Path(TOOL).is_file():
        said = f'E2E_SERVER_TOOL names no program on this computer; window {window}'
        (directory / 'server-logs.txt').write_text(f'NOT COLLECTED: {said}\n')
        t.note('logs_not_collected' + key, said)
        return
    streams = [('server.log', ['server-logs', *window], None)]
    if not EDGES:
        t.note('logs_not_collected' + key, 'edge and relay logs: rehearsal_edges is not set in the development targets')
    for edge in EDGES:
        streams += [(f'edge-{edge}.log', ['edge-logs', edge, *window], None),
                    (f'relay-{edge}.log', ['edge-logs', edge, *window], {'RELAY': '1'})]
    missing, windowed = [], []
    for name, arguments, environment in streams:
        problem, data = _fetch_data(arguments, environment)
        kept, have, got = prepare(data, since - PAD, until + PAD, redact=_redact_of(t))
        gz_name = name + '.gz'
        (directory / gz_name).write_bytes(gzip.compress(kept, compresslevel=6, mtime=0))
        windowed.append(f'{gz_name}: {got} of {have} bytes in the window (gzipped)')
        if problem:
            missing.append(_redacted(t, f'{gz_name}: {problem}'[:200]))
    try:
        where = build.tracker()
    except V.SetupError:
        where = None
    if where:  # the tracker (GlitchTip) the build under test reports to: its host comes from the build's own DSN
        problem, data = _fetch_data(['tracker-events', *where, *window])
        (directory / 'tracker-events.json').write_bytes(data)
        if problem:
            missing.append(_redacted(t, f'tracker-events.json: {problem}'[:200]))
    else:
        missing.append('tracker-events.json: the build under test names no error tracker (no manifest or no DSN)')
    if missing:
        t.log('LOGS NOT COLLECTED: ' + '; '.join(missing))
        t.note('logs_not_collected' + key, '; '.join(missing))
    refs = getattr(t, 'support_refs', None)
    refs = refs if isinstance(refs, (list, tuple, set)) else []
    (directory / 'window.txt').write_text(
        f'{window[0]} .. {window[1]} (inclusive)\n'
        f'support refs: {" ".join(str(ref) for ref in refs)}\n'
        'every server, edge and relay line in this window, redacted and gzipped (<name>.log.gz); '
        'no size cap and no filtering beyond the window\n'
        'tracker-events.json: the error tracker the build reports to, this window; '
        'search each support ref there\n'
        + ''.join(f'WINDOWED {line}\n' for line in windowed)
        + ''.join(f'NOT COLLECTED {line}\n' for line in missing))
