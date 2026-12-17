"""One owner starts a run's runners, and the run says every 5 minutes what each pool holds against what it needs.

golden-20261217: each of 221 cells started its own shortfall with `<pool>.sh start`, behind the scripts' start locks and
each other ("only 0 of 30 machines are free" for every cell; linuxpool's start lock held 15 minutes a call), and nothing
showed that circlepool had fallen to 5 of 30. Now the run's parent alone starts runners, in the background, up to what
the cells still to finish hold at once (plan.wave), and a cell only claims. No warm pool: the run's runners are started
for it and ended when it is over (a kept-up pool got an account banned).

A circlepool host lives 60 minutes, and a cell takes a host only while its lease covers the hold plus
pool.TAKE_MARGIN_MINUTES (runner take). Past that it serves the cells it has and no new one, so it is not counted, and
once nobody holds it it is ended: its CircleCI job is one of the 30 the plan runs at once, which its replacement needs.
A host counts only when it is free or a golden cell holds it (another lane's is not ours to count) and its lease still
covers the longest cell left. The end a host reports itself (pool.runner_lease_left) goes into N.end, which the runner
tool and pool.lease_left read before the dispatch note: a job CircleCI queued behind lane CI (17 minutes median on
2026-12-17) ends that much later. SIGTERM and SIGHUP end the run through the same exit, so its runners are ended too.
"""
from concurrent import futures
import math
import os
from pathlib import Path
import shutil
import signal
import threading
import time

from e2e.core import verdict as V
from e2e.fixtures import pool

INTERVAL = 60
REPORT_EVERY = 300
QUEUE_WAIT = 2700  # circlepool.sh QUEUE_WAIT: a dispatched runner that is not up yet is still on its way this long
MAX_RUN_HOURS = 5  # a GitHub runner's job lives what the run still needs (run_hours), at most this (the scripts take 1-5)
RUN_MARGIN = 1800  # past the plan's end: a cell that runs long, a queue the plan does not see
WORKERS = 8        # lease probes and ends at once


def take_left(name):
    """The least lease `runner take` gives a host with (the hold plus the margin)."""
    return (pool.hold_minutes(name) + pool.TAKE_MARGIN_MINUTES) * 60


def run_hours(remaining):
    """Hours a GitHub runner started now is asked for: what the run still needs by its plan (`remaining` seconds) and
    RUN_MARGIN, 1 to MAX_RUN_HOURS. A run longer than that gets replacements as leases run short (tally)."""
    return max(1, min(MAX_RUN_HOURS, math.ceil((remaining + RUN_MARGIN) / 3600)))


def golden(name):
    try:
        return (pool.LOCKS / name / 'owner').read_text().startswith('golden ')
    except OSError:
        return False


def coming(pool_name, up, now):
    """Runners of `pool_name` dispatched within QUEUE_WAIT (the script's note) that are not up yet."""
    claims, count = pool.SSH_DIR / f'{pool_name}-claims', 0
    for note in claims.glob('*.lease'):
        if f'{pool_name}-{note.stem}' in up or not (claims / note.stem).exists():  # stop/release removes the claim
            continue
        try:
            count += now - int(note.read_text().split()[0]) < QUEUE_WAIT
        except (OSError, ValueError, IndexError):
            pass
    return count


def statics(text, pool_name):
    """The static hosts serving `pool_name` that the board shows up and that are free or a golden cell's: they serve
    any cell but a reboot one, with no lease end."""
    lines = {parts[0]: parts[1:3] for parts in (line.split() for line in text.splitlines()) if len(parts) >= 3}
    reboot = pool.reboot_tagged()
    return [name for name, host in pool.static_hosts().items()
            if host.platform == pool.STATIC_PLATFORMS.get(pool_name) and name not in reboot
            and not name.startswith(pool.BOX_PREFIX) and lines.get(name, [''])[0] == 'up'
            and (lines[name][1] == 'FREE' or golden(name))]


def tally(text, pool_name, now, longest):
    """What the board (its text) shows of `pool_name`: up names, held by golden cells, usable (free or a golden
    cell's, with lease for the longest cell left), coming, and `spent`: up, free, and below any take."""
    up, spent, held, fit = [], [], 0, len(statics(text, pool_name))
    for name, is_up, free in pool.parse_board(text, pool_name):
        if name.rpartition('-')[0] != pool_name or not is_up:
            continue
        up.append(name)
        ours = golden(name)
        held += ours
        left = pool.lease_left(name, now)
        if (free or ours) and (left is None or left >= max(take_left(name), longest)):
            fit += 1
        elif free and left is not None and left < take_left(name):
            spent.append(name)
    return {'up': up, 'held': held, 'usable': fit, 'coming': coming(pool_name, set(up), now), 'spent': spent}


def write_end(name, left, now):
    pool_name, _, slot = name.rpartition('-')
    path = pool.SSH_DIR / f'{pool_name}-claims' / f'{slot}.end'
    temporary = path.with_name(f'{path.name}.{os.getpid()}.tmp')
    temporary.write_text(f'{int(now + left)}\n')
    temporary.replace(path)  # a reader never sees it half written


def _stop(signum, frame):
    raise SystemExit(128 + signum)


class Starter:
    """`with Starter(ledger, wanted, longest, log, remaining):` around a run. wanted() -> {pool: hosts} the cells still to
    finish hold at once; longest() -> the most lease one of them asks; remaining() -> seconds the run still needs by its
    plan (how long a GitHub runner is started for). A failed start is written to <ledger's directory>/pool-starts/<pool>
    for the cells' claims to name (pool.start_problem), and removed by the next start that starts any."""

    def __init__(self, ledger, wanted, longest=lambda: 0, log=print, remaining=lambda: 0):
        self.ledger, self.wanted, self.longest, self.log, self.remaining = Path(ledger), wanted, longest, log, remaining
        self.problems = self.ledger.parent / 'pool-starts'

        self.done = threading.Event()
        self.starts, self.retry, self.probed, self.handlers = {}, {}, set(), {}
        self.thread = threading.Thread(target=self.loop, daemon=True)

    def __enter__(self):
        shutil.rmtree(self.problems, ignore_errors=True)  # a rerun in the same run directory: none of the last run's
        if threading.current_thread() is threading.main_thread():  # SIGTERM, SIGHUP: out through __exit__, as Ctrl-C
            self.handlers = {number: signal.signal(number, _stop) for number in (signal.SIGTERM, signal.SIGHUP)}
        self.thread.start()
        return self

    def __exit__(self, *exception):
        self.done.set()  # no new start, and a start in flight tries no further (pool.start_one `stop`)
        try:
            self.thread.join(INTERVAL)
            for name, start in list(self.starts.items()):
                start.join(pool.START_TIMEOUT + 60)
                if start.is_alive():
                    self.log(f'pools: a {name} start is still running; what it starts ends with its lease')
            self.end_all()
        finally:
            for number, handler in self.handlers.items():
                signal.signal(number, handler)

    def loop(self):
        reported = None
        while True:
            report = reported is None or time.monotonic() - reported >= REPORT_EVERY
            try:
                self.round(report)
            except Exception as problem:  # a board that did not answer: the next round asks again
                self.log(f'pools: this round failed: {type(problem).__name__}: {problem}'[:500])
            if report:
                reported = time.monotonic()
            if self.done.wait(INTERVAL):
                return

    def round(self, report):
        wanted = self.wanted()
        text, now, lines, longest = pool.board() if wanted else '', time.time(), [], self.longest() if wanted else 0
        for pool_name in sorted(wanted):
            self.note_ends(pool_name, [name for name, up, _ in pool.parse_board(text, pool_name)
                                       if up and name.rpartition('-')[0] == pool_name], now)
            seen = tally(text, pool_name, now, longest)
            self.end([name for name in seen['spent'] if (self.ledger / name).exists()])  # ours, free, no cell can take it
            need, have = wanted[pool_name], seen['usable'] + seen['coming']
            if have < need:
                self.start(pool_name, need - have)
            lines.append(f'{pool_name} held {seen["held"]}, up {len(seen["up"])} ({seen["usable"]} usable), '
                         f'coming {seen["coming"]}, need {need}' + (' STARVING' if have < need else ''))
        if report:
            self.log(f'pools: {"; ".join(lines) or "no host needed"}')

    def end(self, names):
        if names:
            with futures.ThreadPoolExecutor(min(WORKERS, len(names))) as workers:
                list(workers.map(lambda name: pool.end_runner(name, self.log, self.ledger), names))

    def note_ends(self, pool_name, names, now):
        """N.end for each up runner whose end is not read from the runner yet: once per dispatch note that it answered."""
        if pool_name not in pool.LEASE_PROBES:
            return
        keys = {}
        for name in names:
            try:
                keys[name] = (name, (pool.SSH_DIR / f'{pool_name}-claims' / f'{name.rpartition("-")[2]}.lease').stat().st_mtime)
            except OSError:
                continue
        asked = [name for name, key in keys.items() if key not in self.probed]

        def probe(name):
            try:
                return name, pool.runner_lease_left(pool.golden_host(name), pool_name)
            except Exception as problem:  # a runner that does not answer yet keeps its dispatch note; asked next round
                self.log(f'pools: could not read the lease of {name}: {type(problem).__name__}: {problem}'[:300])
                return name, None
        if not asked:
            return
        with futures.ThreadPoolExecutor(min(WORKERS, len(asked))) as workers:
            for name, left in workers.map(probe, asked):
                if left is not None and left > 0:
                    write_end(name, left, now)
                    self.probed.add(keys[name])

    def start(self, pool_name, count):
        """Start `count` runners of `pool_name` in the background: one start per pool at a time, none for START_RETRY
        after one started none."""
        running = self.starts.get(pool_name)
        if (running and running.is_alive()) or time.monotonic() < self.retry.get(pool_name, 0) or self.done.is_set():
            return

        def run():
            problem_file = self.problems / pool_name
            try:
                hours = pool.MAX_HOURS.get(pool_name) or run_hours(self.remaining())
            except Exception as problem:  # the plan could not say: the longest a runner lives; the run's end still ends it
                self.log(f'pools: the run\'s remaining time is unknown ({type(problem).__name__}: {problem}), '
                         f'starting {pool_name} runners for {MAX_RUN_HOURS}h'[:400])
                hours = MAX_RUN_HOURS
            try:
                names = pool.start_one(pool_name, count, hours, self.log, self.ledger, stop=self.done)
                self.log(f'pools: started {", ".join(names)}')
                problem_file.unlink(missing_ok=True)
            except V.SetupError as problem:
                self.retry[pool_name] = time.monotonic() + pool.START_RETRY
                self.log(f'pools: could not start {count} {pool_name} runner(s): {problem}'[:600])
                try:  # whole or not at all: a cell reads it at any moment
                    self.problems.mkdir(parents=True, exist_ok=True)
                    temporary = problem_file.with_name(f'{pool_name}.{os.getpid()}.tmp')
                    temporary.write_text(f'{time.strftime("%H:%M:%S")} {problem}'[:600] + '\n')
                    temporary.replace(problem_file)
                except OSError as failed:
                    self.log(f'pools: could not keep the start problem for the cells: {failed}'[:300])
        self.starts[pool_name] = threading.Thread(target=run, daemon=True)
        self.starts[pool_name].start()

    def end_all(self):
        """The run is over: end every runner it started that nobody holds (one another lane took ends with its lease;
        a circlepool one still queued is cancelled)."""
        names = sorted(path.name for path in self.ledger.glob('*')) if self.ledger.is_dir() else []
        if not names:
            return
        try:
            text = pool.board()
        except V.SetupError as problem:
            self.log(f'pools: cannot tell which runners are unclaimed, leaving {len(names)} to their lease: {problem}')
            return
        board = {}
        for name in names:
            board.update({found[0]: found for found in pool.parse_board(text, name.rpartition('-')[0])})
        self.end([name for name in names if name not in board or board[name][2]])  # not up (queued or gone) or free
