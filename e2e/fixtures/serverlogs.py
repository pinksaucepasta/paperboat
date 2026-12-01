"""Server, edge and relay logs for the seconds of a failed cell, through the read-only rehearsal tool. A stream the
tool could not read is said so, in the cell's log, its notes and window.txt: an empty file must not look like a quiet
node."""
import os
from pathlib import Path
import subprocess
import time

TOOL = Path.home() / 'bin' / 'pb-rehearsal-ro'
EDGES = ('eu-1', 'us-west-1')  # the EU and US nodes that serve the rehearsal, by the tool's names (oracle is no edge)
LIMIT = 3_000_000  # bytes kept per stream: the newest ones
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


def _fetch(path, arguments, environment=None):
    """Write the stream to `path`; -> why it is not there, or None."""
    try:
        done = subprocess.run([str(TOOL), *arguments], capture_output=True, timeout=120, check=False,
                              stdin=subprocess.DEVNULL, env=dict(os.environ, **(environment or {})))
        problem = unread(done.returncode, done.stdout, done.stderr)
        data = done.stdout + (b'\n--- stderr ---\n' + done.stderr[-4000:] if problem else b'')
    except (OSError, subprocess.TimeoutExpired) as error:
        problem = f'{type(error).__name__}: {error}'
        data = problem.encode()
    path.write_bytes(data[-LIMIT:])
    return problem


def collect(t, directory, since, until):
    window = [stamp(since - PAD), stamp(until + PAD)]
    if not TOOL.is_file():
        (directory / 'server-logs.txt').write_text(f'{TOOL} is not on this controller; window {window}\n')
        return
    streams = [('server.log', ['server-logs', *window], None)]
    for edge in EDGES:
        streams += [(f'edge-{edge}.log', ['edge-logs', edge, *window], None),
                    (f'relay-{edge}.log', ['edge-logs', edge, *window], {'RELAY': '1'})]
    missing = []
    for name, arguments, environment in streams:
        problem = _fetch(directory / name, arguments, environment)
        if problem:
            missing.append(t.redact(f'{name}: {problem}'[:200]))
    if missing:
        t.log('LOGS NOT COLLECTED: ' + '; '.join(missing))
        t.note('logs_not_collected', '; '.join(missing))
    (directory / 'window.txt').write_text(f'{window[0]} .. {window[1]}\nsupport refs: {" ".join(t.support_refs)}\n'
                                          'GlitchTip: search each support ref; metric paperboat.failure.count '
                                          'grouped by release,operation,stage,code,cause\n'
                                          + ''.join(f'NOT COLLECTED {line}\n' for line in missing))
