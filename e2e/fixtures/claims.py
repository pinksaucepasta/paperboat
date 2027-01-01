"""Claiming machines of the list (core/machines.py), one lock per machine.

A claim is an flock on a file beside the run directories, so parallel cells (and runs there) never share a machine, and
the system frees it when the process dies. A cell takes all the Linux machines it needs at once or none, so no cell holds
one of them while it waits for another. A machine nobody can ever serve is SETUP-FAIL at once; a busy one is waited for.
"""
import fcntl
import os
from pathlib import Path
import time

from e2e.core import machines, platforms as P, verdict as V
from e2e.platforms import guard
from e2e.platforms.ssh import SshHost

POLL = 30
_KEPT = []  # claims a cell would not hand back: referenced so their locks last as long as the process


def served_by(platform):
    """The kind of machine `platform` runs on: a stock container (and a web row's machine) is on a Linux one."""
    return P.LINUX if platform in P.CONTAINERS or platform == P.WEB else platform


def wants_browser(test):
    return any(need == 'browser' or need.startswith('account') for need in test.needs)


def linux_need(test, platform):
    """The Linux machines a cell of `test` on `platform` claims, from the row's declared needs: its devices (on macOS and
    Windows one of them is that machine, the others are Linux peers; a container runs on a Linux machine of its own) and
    one browser runner for a row that has an account or a browser."""
    devices = sum(int(need.partition(':')[2]) for need in test.needs if need.startswith('devices:'))
    if platform in (P.MACOS, P.WINDOWS):
        devices = max(devices - 1, 0)
    return devices + int(wants_browser(test))


def placed_need(test):
    """The Linux machines a row asks for by name (needs placed:N), claimed before the others and not among them."""
    return sum(int(need.partition(':')[2]) for need in test.needs if need.startswith('placed:'))


def lock_directory():
    """Beside the run directories, so every run there sees the same locks."""
    run = os.environ.get('E2E_RUN_DIR')
    parent = Path(run).parent if run else Path(os.environ.get('E2E_RUNS') or Path.home() / 'e2e-runs')
    return parent / '.machine-locks'


class Claim:
    def __init__(self, name, handle, log=lambda text: None):
        self.name, self.log, self._handle = name, log, handle

    def keep(self, why):
        """Do not hand the machine back while this process lives."""
        _KEPT.append(self)
        self.log(f'NOT freeing {self.name}: {why}')

    def release(self):
        if self not in _KEPT:
            self._handle.close()  # closing ends the flock; again is harmless


def try_claim(name, log=lambda text: None):
    """The Claim, or None while another cell holds the machine."""
    directory = lock_directory()
    directory.mkdir(parents=True, exist_ok=True)
    handle = open(directory / name, 'a', encoding='utf-8')
    try:
        fcntl.flock(handle, fcntl.LOCK_EX | fcntl.LOCK_NB)
    except BlockingIOError:
        handle.close()
        return None
    return Claim(name, handle, log)


def release(claims, log=lambda text: None):
    for claim in claims:
        try:
            claim.release()
        except OSError as problem:  # the others must still be freed; this one goes with the process
            log(f'could not free {claim.name}: {problem}')


def take(names, count, log=lambda text: None):
    """`count` claims among `names` (tried in that order), or [] with nothing held."""
    lock_directory().mkdir(parents=True, exist_ok=True)
    with open(lock_directory() / '.take', 'a', encoding='utf-8') as gate:
        fcntl.flock(gate, fcntl.LOCK_EX)  # one taker at a time: two never each hold half of what both need
        claims = []
        for name in names:
            if len(claims) == count:
                break
            claim = try_claim(name, log)
            if claim:
                claims.append(claim)
        if len(claims) < count:
            release(claims, log)
            return []
        return claims


def reboot_cell():
    """True in a cell whose row reboots its machines (plan.Row.reboot)."""
    return os.environ.get('E2E_REBOOT_HOSTS') == '1'


def reboot_tagged():
    return {name for name, machine in machines.read().items() if machine.reboot}


def candidates(platform, among=None):
    """The names that can serve `platform`, in file order; a reboot cell tries the `reboot` machines first, every other
    cell tries them last."""
    found = [machine for machine in machines.read().values()
             if machine.platform == served_by(platform) and (among is None or machine.name in among)]
    return [machine.name for machine in sorted(found, key=lambda machine: machine.reboot != reboot_cell())]


def golden_host(name):
    """The SshHost of a claimed machine, only for one of the list."""
    machine = machines.read().get(name)
    alias = machine.alias if machine else name
    guard.require_golden(name, alias)
    return SshHost(alias, claimed_as=name)


# How a claim waits: each returns a function that waits a moment and answers True, or False when its time is used up.
def queued(wait):
    """A cell that holds nothing yet (context.RunnerWait's queue budget)."""
    def pause():
        if wait.queue_left <= 0:
            return False
        wait.queued(POLL)
        return True
    return pause


def held(wait):
    """A cell that already holds machines: the shorter budget, so two that wait for each other both end."""
    def pause():
        if wait.left <= 0:
            return False
        wait.idle(POLL)
        return True
    return pause


def clock(seconds):
    """Outside a cell (a build)."""
    deadline = time.monotonic() + seconds

    def pause():
        if time.monotonic() >= deadline:
            return False
        time.sleep(POLL)
        return True
    return pause


def claim(platform, count, prepare, pause, log=lambda text: None, among=None):
    """[(Claim, prepare(name))] of `count` machines serving `platform`, all or none. prepare raises SetupError to reject
    a machine, which is not asked again."""
    names = candidates(platform, among)
    wanted = f'{count} {served_by(platform)} machine(s)' + (f' among {", ".join(sorted(among))}' if among is not None else '')
    if len(names) < count:
        raise V.SetupError(f'this needs {wanted} at once and {machines.path()} lists {len(names)}')
    rejected, said = {}, False
    # shortcut: no queue order; a cell that needs several machines can be passed over by cells needing one until those run out
    while True:
        usable = [name for name in names if name not in rejected]
        if len(usable) < count:
            raise V.SetupError(f'this needs {wanted}; not usable: {"; ".join(rejected.values())[:1200]} '
                               f'(list: {machines.path()})')
        claims = take(usable, count, log)
        if claims:
            found = []
            try:
                for one in claims:
                    try:
                        found.append((one, prepare(one.name)))
                    except V.SetupError as problem:
                        rejected[one.name] = f'{one.name}: {problem}'[:600]
                        log(f'rejected machine {rejected[one.name]}')
                        break
            finally:
                if len(found) < count:
                    release(claims, log)
            if len(found) == count:
                return found
            continue
        if not said:
            said = True
            log(f'waiting for {wanted}')
        if not pause():
            raise V.SetupError(f'no free machine in time: {wanted}, all held by other cells (list: {machines.path()})')
