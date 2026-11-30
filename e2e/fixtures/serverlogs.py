"""Server, edge and relay logs for the seconds of a failed cell, through the read-only rehearsal tool."""
from pathlib import Path
import subprocess
import time

TOOL = Path.home() / 'bin' / 'pb-rehearsal-ro'
EDGES = ('eu-1', 'anvit')  # the nodes that serve the rehearsal (oracle is not an edge)
LIMIT = 3_000_000  # bytes kept per stream: the newest ones
PAD = 15  # seconds either side of the cell


def stamp(seconds):
    return time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime(seconds))


def _fetch(path, arguments, environment=None):
    import os
    try:
        done = subprocess.run([str(TOOL), *arguments], capture_output=True, timeout=120, check=False,
                              stdin=subprocess.DEVNULL, env=dict(os.environ, **(environment or {})))
        data = done.stdout + (b'\n--- stderr ---\n' + done.stderr[-4000:] if done.returncode else b'')
    except (OSError, subprocess.TimeoutExpired) as error:
        data = f'{type(error).__name__}: {error}'.encode()
    path.write_bytes(data[-LIMIT:])


def collect(t, directory, since, until):
    window = [stamp(since - PAD), stamp(until + PAD)]
    if not TOOL.is_file():
        (directory / 'server-logs.txt').write_text(f'{TOOL} is not on this controller; window {window}\n')
        return
    _fetch(directory / 'server.log', ['server-logs', *window])
    for edge in EDGES:
        _fetch(directory / f'edge-{edge}.log', ['edge-logs', edge, *window])
        _fetch(directory / f'relay-{edge}.log', ['edge-logs', edge, *window], {'RELAY': '1'})
    (directory / 'window.txt').write_text(f'{window[0]} .. {window[1]}\nsupport refs: {" ".join(t.support_refs)}\n'
                                          'GlitchTip: search each support ref; metric paperboat.failure.count '
                                          'grouped by release,operation,stage,code,cause\n')
