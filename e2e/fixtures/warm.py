"""A warm pool for one run: every host the plan needs, claimed before its first cell starts (`e2e run --preclaim`).

Cells that queue for hosts at claim time wait on a saturated pool (golden-gaps/TIMINGS.md: "queued for 5 Linux host(s) at
once, holding 0" for 93-114 minutes). The parent of a run takes the hosts first and keeps them locked under its own
claims (they are renewed); a cell that would claim one of them adopts it instead: the lock's owner text becomes the cell's
purpose, so that cell's claim renews and frees it as any other. A host that is not adopted is freed by the parent when the
run ends; one that is adopted is freed by its cell, as before. Nothing else about a claim changes: the lease, the
cleanliness and the golden checks still happen in the cell's own prepare().

State: the file named by E2E_WARM (a run's own), {host name: pool name}, under a flock. Without that variable nothing here
does anything.
"""
import contextlib
import fcntl
import json
import math
import os
from pathlib import Path
import signal
from concurrent import futures
from types import SimpleNamespace

from e2e.core import platforms as P
from e2e.fixtures import pool

ENV = 'E2E_WARM'
OWNER = 'golden warm '  # a warm host's lock owner text begins so (then the run, then the pool); an adopted one names its cell
POOLS = {'linux': P.LINUX_POOL, 'macos': 'macpool', 'windows': 'winpool'}


def state_path():
    return os.environ.get(ENV) or ''


@contextlib.contextmanager
def locked(path):
    with open(f'{path}.lock', 'w') as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        try:
            found = json.loads(Path(path).read_text())
        except (OSError, ValueError):
            found = {}
        try:
            yield found
        finally:
            Path(path).write_text(json.dumps(found))


def available(pool_name, rejected=()):
    """The warm hosts of `pool_name` (e.g. `linuxpool`) nobody has adopted yet, in the order they were claimed."""
    path = state_path()
    if not path:
        return []
    with locked(path) as found:
        return [name for name, pool_of in found.items() if pool_of == pool_name and name not in rejected]


def adopt(name, purpose, session=None, log=lambda text: None):
    """True when `name` was a warm host: it is the caller's now (lock owner text, and with `session` the lock's session,
    for a claim made under another one). A host can be adopted once."""
    path = state_path()
    if not path:
        return False
    with locked(path) as found:
        if name not in found:
            return False
        del found[name]
        lock = pool.LOCKS / name
        (lock / 'owner').write_text(purpose + '\n')
        if session:
            (lock / 'session').write_text(session + '\n')
    log(f'adopted the warm host {name}')
    return True


def wants(peak):
    """{pool name: hosts} from the plan's peak held ({'linux': 27.25, 'macos': 8, ...}; a browser runner is a share of
    a host, so round up). `browser` is part of linux."""
    return {POOLS[key]: math.ceil(count - 1e-9) for key, count in peak.items() if key in POOLS and count > 0}


def fill(path, wanted, need, purpose, log=print, claims=None):
    """Claim up to `wanted` ({pool name: hosts}) free hosts, lease permitting later, before the first cell. Writes the
    state file, sets E2E_WARM, and returns the claims the caller keeps until the run ends (release()). `claims`: the list
    the claims are appended to as they are made, so that a caller whose fill is interrupted still holds every one."""
    Path(path).parent.mkdir(parents=True, exist_ok=True)
    Path(path).write_text('{}')
    os.environ[ENV] = str(path)
    claims = [] if claims is None else claims
    rejected = {}
    for pool_name, count in sorted(wanted.items()):
        taken = 0
        for name in pool.candidates(pool_name, need, rejected, log):
            if taken >= count:
                break
            claim = pool.try_claim(name, f'{purpose} {pool_name}', log)
            if not claim:
                continue
            claims.append(claim)  # before the state file: a claim nobody is told about is freed by release() all the same
            with locked(path) as found:
                found[name] = pool_name
            taken += 1
        log(f'warm pool: {taken} of {count} {pool_name} hosts claimed')
    return claims


def release(claims, log=print):
    """The run is over: free what no cell adopted (an adopted host's lock belongs to its cell), stop looking for warm hosts."""
    path = state_path()
    if path:
        with locked(path) as found:
            left = set(found)
        for claim in claims:
            if claim.name in left:
                pool.free_quietly(claim, log)
    os.environ.pop(ENV, None)


PREWARM_WORKERS = 8


def prewarm(claims, log=print, engines=('chromium',)):
    """Playwright and `engines` on every warm Linux host, in parallel (PREWARM_WORKERS at a time), before the first cell:
    the cold install takes minutes, and the cells that land on one browser host would each wait behind it
    (fixtures/browser.py install_engine, once per host by its marker, so a later call is a no-op). A host whose install
    failed is logged once, taken out of the warm state (no cell is offered it) and freed from `claims`."""
    from e2e.core import verdict as V
    from e2e.fixtures import browser
    shim = SimpleNamespace(log=log, redact=lambda text: text)

    def one(name):
        for engine in engines:
            try:
                browser.install_engine(shim, pool.ssh_alias(name), engine)
            except (V.SetupError, OSError) as problem:
                return name, f'playwright {engine} failed: {problem}'
        return name, None

    names = available(P.LINUX_POOL)
    if not names:
        return
    log(f'warm pool: playwright {", ".join(engines)} on {len(names)} Linux host(s)')
    with futures.ThreadPoolExecutor(min(PREWARM_WORKERS, len(names))) as workers:
        failed = [(name, why) for name, why in workers.map(one, names) if why]
    with locked(state_path()) as found:
        for name, _ in failed:
            found.pop(name, None)
    for name, why in failed:
        log(f'warm pool: dropping {name}: {why}')
        for claim in claims:
            if claim.name == name:
                pool.free_quietly(claim, log)


def _stop(signum, frame):
    raise SystemExit(128 + signum)


@contextlib.contextmanager
def held(path, wanted, need, purpose, log=print):
    """fill() for the length of the block, then release(), on every way out: the block's end or exception, Ctrl-C, SIGTERM
    and SIGHUP (turned into SystemExit while the block runs). Only a SIGKILL or a crash of the machine leaves the locks,
    and a lock nobody renews expires by itself (pool.HOLD_MINUTES). `held` must be entered in the main thread."""
    before = {number: signal.signal(number, _stop) for number in (signal.SIGTERM, signal.SIGHUP)}
    claims = []
    try:
        fill(path, wanted, need, purpose, log, claims)
        yield claims
    finally:
        try:
            release(claims, log)
        finally:
            for number, handler in before.items():
                signal.signal(number, handler)
