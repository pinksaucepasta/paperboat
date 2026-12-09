"""Our Azure VMs (static hosts named az-*) run only while a run needs them: `held(names)` starts the deallocated ones,
waits until each answers over ssh, and deallocates exactly those it started when the run ends, whatever happened (an
error, Ctrl-C, SIGTERM). A VM that was already running is left as it was found.

The names it started are written to <run dir>/azure.json first, so a controller that died hard (kill -9) can still be
cleaned up: `python3 -m e2e azure stop --run-dir DIR`. Never leave a VM running: an idle one bills by the hour.

`e2e run` starts the reboot hosts (fixtures/pool.py) when its plan has a row that reboots its hosts (G-47), plus any
named with --azure. Commands go to the `az` CLI (E2E_AZ overrides its path); nothing secret is passed or printed."""
import concurrent.futures as futures
import contextlib
import json
import os
from pathlib import Path
import shutil
import signal
import subprocess
import time

from e2e.core import verdict as V

READY_BOUND = 420   # seconds from `az vm start` until ssh answers (measured ~67 s for Linux; Windows boots slower)
STOP_BOUND = 600
RUNNING = 'VM running'
DEALLOCATED = 'VM deallocated'


def az_path():
    return os.environ.get('E2E_AZ') or shutil.which('az') or str(Path.home() / '.local' / 'bin' / 'az')


def az(*arguments, timeout=300):
    done = subprocess.run([az_path(), *arguments, '--only-show-errors'], capture_output=True, text=True,
                          timeout=timeout, stdin=subprocess.DEVNULL, check=False)
    if done.returncode:
        raise V.SetupError(f'az {arguments[0]} {arguments[1]} failed (exit {done.returncode}): {done.stderr.strip()[-300:]}')
    return done.stdout


def vms():
    """{name: (resource group, power state)} of every VM of the subscription."""
    out = az('vm', 'list', '-d', '--query', '[].{name:name, group:resourceGroup, power:powerState}', '-o', 'json')
    return {item['name']: (item['group'], item.get('power') or '') for item in json.loads(out or '[]')}


def answers(name, bound=READY_BOUND, probe=None, sleep=time.sleep, clock=time.monotonic):
    """True once `name` answers over ssh (its static host alias) within `bound` seconds."""
    if probe is None:
        from e2e.fixtures import pool
        probe = lambda: pool.golden_host(name).probe()
    deadline = clock() + bound
    while True:
        if probe():
            return True
        if clock() >= deadline:
            return False
        sleep(10)


def record(path, names):
    if path:
        Path(path).parent.mkdir(parents=True, exist_ok=True)
        Path(path).write_text(json.dumps(sorted(names)) + '\n')


def recorded(path):
    if not path:
        return []
    try:
        return json.loads(Path(path).read_text())
    except (OSError, ValueError):
        return []


def start(names, log=print, state=None, wait=None, into=None):
    """Start the deallocated/stopped ones of `names`; -> the names this call started (all of them answer over ssh).
    `into` gets them before any start, so a caller still knows what to stop when this raises."""
    wait = wait or answers
    found = vms()
    missing = [name for name in names if name not in found]
    if missing:
        raise V.SetupError(f'no Azure VM named {", ".join(missing)}')
    todo = [name for name in names if found[name][1] != RUNNING]
    record(state, set(todo) | set(recorded(state)))  # before the start: a crash right after still knows what to stop
    if into is not None:
        into.extend(todo)
    for name in todo:
        log(f'azure: starting {name} ({found[name][1] or "unknown state"})')
    with futures.ThreadPoolExecutor(max_workers=max(len(todo), 1)) as workers:
        list(workers.map(lambda name: az('vm', 'start', '-g', found[name][0], '-n', name, timeout=READY_BOUND), todo))
        late = [name for name, ok in zip(todo, workers.map(wait, todo)) if not ok]
    if late:
        raise V.SetupError(f'azure: {", ".join(late)} did not answer over ssh within {READY_BOUND}s of its start')
    return todo


def stop(names, log=print, state=None):
    """Deallocate `names` and check each says so; -> the ones that did not (they still bill)."""
    if not names:
        return []
    found = vms()
    present = [name for name in names if name in found]
    with futures.ThreadPoolExecutor(max_workers=len(present) or 1) as workers:
        def one(name):
            try:
                az('vm', 'deallocate', '-g', found[name][0], '-n', name, timeout=STOP_BOUND)
                return None
            except (V.SetupError, subprocess.TimeoutExpired) as problem:
                return f'{name}: {problem}'
        problems = [problem for problem in workers.map(one, present) if problem]
    now = vms()
    left = [name for name in present if now.get(name, ('', DEALLOCATED))[1] != DEALLOCATED]
    for problem in problems:
        log(f'azure: {problem}')
    if left:
        log(f'azure: STILL RUNNING (bills by the hour, deallocate by hand): {", ".join(left)}')
    else:
        log(f'azure: deallocated {", ".join(present)}')
        record(state, set(recorded(state)) - set(present))
    return left


@contextlib.contextmanager
def held(names, log=print, state=None):
    """Start `names` for the body; deallocate the ones started here afterwards. SIGTERM ends the body like Ctrl-C."""
    names = list(dict.fromkeys(names))
    if not names:
        yield []
        return
    previous = signal.getsignal(signal.SIGTERM)

    def terminate(*_):
        raise SystemExit(143)
    signal.signal(signal.SIGTERM, terminate)
    started = []
    try:
        start(names, log, state, into=started)
        yield started
    finally:
        try:
            stop(started, log, state)
        finally:
            signal.signal(signal.SIGTERM, previous)


def main(command, names, run_dir=''):
    """`python3 -m e2e azure status|start|stop [NAMES] [--run-dir DIR]`."""
    state = Path(run_dir) / 'azure.json' if run_dir else None
    if command == 'status':
        for name, (group, power) in sorted(vms().items()):
            if not names or name in names:
                print(f'{name}\t{group}\t{power}')
        return 0
    if command == 'start':
        start(names, state=state)
        return 0
    targets = names or (recorded(state) if state else [])
    return 1 if stop(targets, state=state) else 0
