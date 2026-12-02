"""One cell (test x platform x copy) in its own process: `python3 -m e2e cell ...`.

Two clocks run. Setup time (claiming runners, install, sign-up) has SETUP_BUDGET; everything else has the test's
own timeout. Waiting for a free runner counts against neither: it has its own budget (context.RunnerWait). Either
clock ending, or SIGTERM from the runner, raises inside the body, so the cell still writes its verdict, takes
evidence and cleans up.
"""
import os
from pathlib import Path
import signal
import threading
import time

from e2e.core import meta, verdict as V
from e2e.core.context import T

SETUP_BUDGET = 1800
CLEANUP_GRACE = 900  # evidence + cleanup, after the verdict is written


class CellTimeout(BaseException):
    """BaseException: a body's `except Exception` retry loop must not swallow the deadline."""


def _watchdog(t, stop):
    spent = {True: 0.0, False: 0.0}
    last, epoch = time.monotonic(), 0
    while not stop.wait(1):
        now = time.monotonic()
        if getattr(t, 'clock_epoch', 0) != epoch:  # a grouped cell starts a new row: its own clocks (core/group.py)
            epoch, spent = t.clock_epoch, {True: 0.0, False: 0.0}
        if t.runner_wait.waiting:
            last = now
            continue
        in_setup = t._setup_depth > 0
        spent[in_setup] += now - last
        last = now
        limit = SETUP_BUDGET if in_setup else getattr(t, 'timeout_now', 0) or t.test.timeout
        if spent[in_setup] > limit:
            t.log(f'{"setup" if in_setup else "test"} time exceeded {limit}s')
            os.kill(os.getpid(), signal.SIGALRM)
            return


def run_cell(test_id, platform, copy, run_id, directory, broken=''):
    test = meta.load(test_id)
    t = T(test, platform, run_id, copy, Path(directory), broken=broken)
    stop = threading.Event()
    armed = [True]

    def expire(signum, frame):
        if armed[0]:
            armed[0] = False  # once: the deadline must not interrupt evidence or cleanup
            raise CellTimeout(f'deadline reached (signal {signum})')

    signal.signal(signal.SIGALRM, expire)
    signal.signal(signal.SIGTERM, expire)
    thread = threading.Thread(target=_watchdog, args=(t, stop), daemon=True)
    thread.start()
    original = t._write

    def write_and_disarm(record):
        armed[0] = False
        stop.set()
        original(record)

    t._write = write_and_disarm
    record = t.execute()
    return V.EXIT[record['verdict']]
