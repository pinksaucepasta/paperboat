"""A cell takes every Linux host it will need at once, before its first claim, or none of them.

Cells of all `e2e run` parents on this machine share the same few Linux hosts. When each claimed them one by one, nine
cells once held one host each while waiting for a second. Now a cell's reservation is the runner locks themselves: all
of them are taken under one flock, and when they are not all there, none is kept. So no cell ever waits for a Linux
host while it holds one. What frees a reservation is what frees any claim: the cell's cleanup (also on SIGTERM), and
for a process that died, the lock's expiry (pool.HOLD_MINUTES). Hosts other lanes hold are simply not free.

The state file (E2E_HOST_BUDGET) holds only the queue, so a cell needing many hosts is not passed over for ever by
cells needing one: once it has waited PRIORITY_AFTER, younger cells take hosts only if enough stay free for it. That
claim to hosts is ignored while it needs more than are free or held by golden cells (the rest being other lanes'). An
entry whose process is gone, or that stopped asking, is dropped.
"""
import contextlib
import fcntl
import json
import os
from pathlib import Path
import time

from e2e.core import platforms as P, verdict as V
from e2e.fixtures import pool

LINUX = 'linuxpool'
POLL = 30
PRIORITY_AFTER = 600
STALE = 600             # a queue entry nobody has refreshed (its cell is stuck or its pid was reused)
FORGET_REJECTED = 900   # a host that did not answer is tried again after this


def linux_need(test, platform):
    """The Linux hosts a cell of `test` on `platform` claims, from the row's declared needs: its devices (on macOS and
    Windows one of them is that machine, the others are Linux peers; containers each run on a Linux host of their own)
    and one browser runner for a row that has an account or a browser. selftests/test_hostbudget.py runs every row on
    every platform and compares this with what it claims."""
    devices = sum(int(need.partition(':')[2]) for need in test.needs if need.startswith('devices:'))
    if platform in (P.MACOS, P.WINDOWS):
        devices = max(devices - 1, 0)
    browser = any(need == 'browser' or need.startswith('account') for need in test.needs)
    return devices + int(browser)


def state_path():
    return Path(os.environ.get('E2E_HOST_BUDGET') or Path.home() / '.cache' / 'paperboat-e2e' / 'linux-budget.json')


@contextlib.contextmanager
def queue():
    """{ticket: entry}, under the lock every cell on this machine takes hosts under; what is left in it is saved."""
    path = state_path()
    path.parent.mkdir(parents=True, exist_ok=True)
    with open(f'{path}.lock', 'w') as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        try:
            waiting = dict(json.loads(path.read_text())['waiting'])
        except (OSError, ValueError, KeyError, TypeError):
            waiting = {}
        try:
            yield waiting
        finally:
            temporary = path.with_name(f'{path.name}.{os.getpid()}.tmp')
            temporary.write_text(json.dumps({'waiting': waiting}))
            temporary.replace(path)


def alive(pid):
    try:
        os.kill(pid, 0)
    except ProcessLookupError:
        return False
    except PermissionError:
        return True
    return True


def held_by_golden_cells(board):
    names = [name for name, up, _ in pool.parse_board(board, LINUX) if up]
    names += [host.name for host in pool.static_hosts().values() if host.platform == P.LINUX]
    held = 0
    for name in names:
        try:
            held += (pool.LOCKS / name / 'owner').read_text().startswith('golden ')
        except OSError:
            pass
    return held


def release(claims, log=lambda text: None):
    for claim in claims:
        try:
            claim.release()
        except Exception as problem:  # the others must still be freed; this one expires
            log(f'could not free {claim.name}: {problem}')


def take_all(ticket, count, need, purpose, rejected, log=lambda text: None):
    """`count` claims, or None with nothing held."""
    with queue() as waiting:
        now = time.time()
        for other, entry in list(waiting.items()):
            if not alive(entry['pid']) or now - entry['seen'] > STALE:
                del waiting[other]
        mine = waiting.setdefault(ticket, {'pid': os.getpid(), 'hosts': count, 'since': now})
        mine['seen'] = now
        free = pool.candidates(LINUX, need, rejected, log)
        usable = len(free) + held_by_golden_cells(pool.board())
        kept_for_others = sum(
            entry['hosts'] for other, entry in waiting.items()
            if (entry['since'], other) < (mine['since'], ticket) and now - entry['since'] >= PRIORITY_AFTER
            and entry['hosts'] <= usable)
        if len(free) - kept_for_others < count:
            return None
        claims = []
        try:
            for name in free:
                claim = pool.try_claim(name, purpose, log)
                if claim:
                    claims.append(claim)
                if len(claims) == count:
                    del waiting[ticket]
                    return claims
        except BaseException:
            release(claims, log)
            raise
        release(claims, log)  # another lane took some between the board and the take
        return None


def leave(ticket):
    with queue() as waiting:
        waiting.pop(ticket, None)


def reserve(t, count, need, purpose, prepare):
    """`count` Linux claims, each accepted by prepare(name) (SetupError rejects a host). All or nothing: while any is
    missing or rejected, the cell holds none and waits in the queue, out of its queue budget (t.runner_wait), which
    counts against neither its setup nor its test time. SetupError when that budget is used up."""
    ticket = f'{os.getpid()}-{t.tag}'
    rejected, since, last, said = {}, {}, 'not enough free hosts', False
    try:
        while True:
            for name in [name for name, when in since.items() if time.monotonic() - when > FORGET_REJECTED]:
                del since[name], rejected[name]
            claims = take_all(ticket, count, need, purpose, rejected, t.log)
            if claims:
                accepted = False
                try:
                    for claim in claims:
                        try:
                            prepare(claim.name)
                        except V.SetupError as problem:
                            last = rejected[claim.name] = f'{claim.name}: {problem}'[:600]
                            since[claim.name] = time.monotonic()
                            t.log(f'rejected runner {last}; freeing all {count} reserved Linux hosts')
                            break
                    else:
                        accepted = True
                finally:
                    if not accepted:
                        release(claims, t.log)
                if accepted:
                    t.log(f'reserved {count} Linux host(s): {", ".join(claim.name for claim in claims)}')
                    return claims
            if t.runner_wait.queue_left <= 0:
                raise V.SetupError(f'could not get {count} Linux host(s) at once within the queue budget of '
                                   f'{t.runner_wait.queue_budget}s (need {need}s of lease); holding none; last: {last}')
            if not said:
                said = True
                t.log(f'queued for {count} Linux host(s) at once, holding none')
            t.runner_wait.queued(POLL)
    finally:
        leave(ticket)
