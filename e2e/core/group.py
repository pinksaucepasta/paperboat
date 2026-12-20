"""Grouped mode: one cell per platform and copy runs many rows on one shared fixture (`e2e run --grouped`).

    python3 -m e2e group <name> <platform> <copy> --rows G-10,G-11,G-09 --run-id ID --run-dir DIR --directory CELLDIR

The cell signs up one throwaway account, claims every host its rows need together once (Linux hosts first, a Mac or
Windows host last), shares one browser runner per account, pairs a machine to an account when the first row asks for
one, buys a team when the first row asks for one, and runs its rows in the order core/plan.py gives: SHARED rows, then
LAST rows. A row is the unchanged row module: it gets a RowT, which looks like T but has its own steps, notes,
transcript, cleanups and verdict, and takes its account, machines, team and browser from the cell.

Every row ends with its own result.json under <run dir>/<id>/<platform>/<copy>/, as a cell of its own would. What
belongs to no row (the shared fixture's setup, its cleanup, the leftovers check of every host) is the cell's own record,
`CELL-<name>`, under <run dir>/GROUP-<name>/<platform>/<copy>/.

A row that leaves the shared fixture unusable (a machine that does not come back, an account whose session is gone) is
not blamed on the rows after it: they are SETUP-FAIL and name the row and the cause.
"""
import contextlib
import dataclasses
import json
import math
import os
from pathlib import Path
import signal
import threading
import time
import traceback

from e2e.core import meta, plan, platforms as P, verdict as V
from e2e.core.cell import CellTimeout, _watchdog
from e2e.core.context import T, blame_lost_runner
from e2e.fixtures import durations

HEAL_SECONDS = 150  # a machine a row left stopped has this long to be online again


def cell_id(name):
    """The record id of a group's own end (fixture setup, cleanup, leftovers), beside its rows' records."""
    return f'CELL-{name}'


def group_dir(name):
    return f'GROUP-{name}'


def setups(tests, platform):
    """What the union of the rows asks the cell to claim: {'account': bool, 'devices': {platform: count}}. Machines are
    shared by the order a row asks for them, so the cell needs as many of each platform as its hungriest row. A row's
    `devices:N` is N machines of the cell's platform, but on macOS and Windows one of them and the rest Linux."""
    account, wanted = False, {}
    for test in tests:
        account = account or any(need == 'browser' or need.startswith('account') for need in test.needs)
        count = sum(int(need.partition(':')[2]) for need in test.needs if need.startswith('devices:'))
        mine = {P.LINUX: count} if platform in (P.LINUX, P.WEB) else (
            {platform: 1, P.LINUX: count - 1} if count else {})
        for key, number in mine.items():
            wanted[key] = max(wanted.get(key, 0), number)
    return {'account': account, 'devices': {key: number for key, number in wanted.items() if number}}


def lease_term(test, platform, data=None):
    """Seconds of lease one row adds to its cell: what it alone would ask for, without the setup and margin."""
    p95 = durations.measured_p95(data or {'cells': {}, 'tests': {}}, test.id, platform)
    return test.timeout if p95 is None else min(test.timeout, int(1.5 * p95) + durations.ADDED_SINCE_MEASURED.get(test.id, 0))


GROUP_MARGIN = 300  # seconds on top of the planner's estimate of a group cell: evidence and a slower day


def group_lease(tests, platform, data=None):
    """Seconds of lease a group cell asks of every runner it claims. A runner's lease cannot be extended (a GitHub or
    CircleCI job ends at its hour), so the ask must cover every row to its own limit: the later of the planner's estimate
    of the cell (fixture, P95_FACTOR x the rows' measured steps, cleanup) and the end of the row that ends last (the
    steps before it at that pace, then its own lease_term), plus GROUP_MARGIN, at most what the rows ask one by one.
    Summing each row's own ask (setup, margin and 1.5 x p95 of a whole cell, every time) asked 5,000-12,000 s for cells
    the plan keeps under 30 minutes (golden-20261217); the estimate alone (be50c2272a) left 53 of 61 rows asking more
    than the cell did, so a slow day ended the host under a running row."""
    fixture, steps, cleanup = plan.cell_parts(list(tests), platform)
    rows = durations.SETUP_SECONDS + sum(lease_term(test, platform, data) for test in tests) + durations.LEASE_MARGIN
    cell = fixture + math.ceil(durations.P95_FACTOR * steps) + cleanup
    done = fixture
    for test in tests:
        cell = max(cell, done + lease_term(test, platform, data) + cleanup)
        done += math.ceil(durations.P95_FACTOR * plan.row_steps(test, platform)[0])
    return min(rows, cell + GROUP_MARGIN)


def row_start_problem(shared, test, data=None, now=None):
    """Why the row must not start on this fixture, or None: a host whose lease ends before the row's own limit would be
    taken from under it (a lease cannot be extended: runner keep). The row is SETUP-FAIL, a rerun on a fresh host."""
    ends = [watch.lease_end for watch in shared.base._runners if watch.lease_end is not None]
    need = lease_term(test, shared.base.platform, data) + plan.CLEANUP
    left = int(min(ends) - (time.time() if now is None else now)) if ends else None
    if left is not None and left < need:
        return (f'{test.id} did not start: the cell\'s host lease ends in {max(left, 0)}s and the row may take {need}s '
                f'(its own limit and the cleanup); rerun it on a fresh host')
    return None


def group_test(tests, platform, data=None, name='group'):
    """The Test the cell's own T carries: the union of its rows' needs, for the claims (lease, Linux hosts)."""
    wanted = setups(tests, platform)
    needs = (['account', 'browser'] if wanted['account'] else [])
    count = sum(wanted['devices'].values())
    if count:
        needs.append(f'devices:{count}')
    return meta.Test(
        id=group_dir(name), title='shared fixture of a grouped cell', platforms=(platform,),
        asserts=('the shared fixture is set up and cleaned',), timeout=sum(test.timeout for test in tests),
        needs=tuple(needs), breaks={}, operator=any(test.operator for test in tests), module=__name__, body=None,
        lease_term=group_lease(tests, platform, data))


def row_directory(run_dir, test_id, platform, copy):
    return Path(run_dir) / test_id / platform / str(copy)


class Shared:
    """The cell's account(s), machines and team, made on first use and kept for every row after it."""

    def __init__(self, base, tests):
        self.base, self.tests = base, tests
        self.wanted = setups(tests, base.platform)
        self.accounts, self.machines, self.slots, self.made, self.errors = {}, {}, {}, {}, {}
        self.broken = ''  # why the later rows cannot run: the fixture failed or a row left it unusable
        self.lock = threading.Lock()

    def prepare(self):
        """Every claim of the cell, before any row's first step: the account (and with it the browser runner and the
        Linux reservation), the Linux machines, last the Mac or Windows one. Nothing is installed or paired yet."""
        base = self.base
        with base.setup('claim the shared fixture'):
            if self.wanted['account']:
                self.account('owner')
            for platform in sorted(self.wanted['devices'], key=lambda name: name != P.LINUX):  # Linux, then the Mac
                self.slots[platform] = [base.device('spare', platform) for _ in range(self.wanted['devices'][platform])]

    def once(self, key, make, who):
        """make(base) once; a failure is kept and every row that asks later gets the same one, naming the first."""
        with self.lock:
            if key in self.errors:
                raise V.SetupError(self.errors[key])
            if key not in self.made:
                try:
                    self.made[key] = make(self.base)
                except BaseException as problem:
                    self.errors[key] = f'the shared {key[0]} could not be made for {who}: {type(problem).__name__}: {problem}'[:1500]
                    raise
            return self.made[key]

    def account(self, role, who='a row'):
        from e2e.fixtures import accounts
        return self.once(('account', role), lambda base: accounts.create(base, role), who)

    def machine(self, account, platform, index, role, name, who):
        """The `index`-th machine of `platform` a row asks for under `account`: paired on the first ask."""
        from e2e.fixtures import devices
        key = ('machine', account.ref, platform, index)

        def make(base):
            free = self.slots.get(platform) or []
            if not free:
                raise V.SetupError(f'{who} asks for more {platform} machines than the cell claimed for its rows '
                                   f'({self.wanted["devices"]}): declare them in its needs')
            device = free.pop(0)
            devices.provision(base, device, account, name or base.unique(role[:6]))
            self.machines[key] = (account, device)
            return device
        return self.once(key, make, who)

    def check(self):
        """None while the fixture is usable, else why not. A machine a row stopped or took offline is started again
        first (what a LAST row such as G-12 leaves behind); anything else it cannot do is the answer."""
        from e2e.fixtures import devices
        problems = []
        for (_, ref, platform, index), (account, device) in self.machines.items():
            try:
                if device._offline is not None:
                    device.come_online()
                if not device.running():
                    device.daemon_start()
                devices.wait_online(self.base, account, device.name, timeout=HEAL_SECONDS)
            except Exception as problem:
                problems.append(f'{device.label} is not usable: {type(problem).__name__}: {str(problem)[:300]}')
        owner = self.made.get(('account', 'owner'))
        if owner is not None:
            try:
                owner.machines()
            except Exception as problem:
                problems.append(f'the account session is gone: {type(problem).__name__}: {str(problem)[:300]}')
        return '; '.join(problems) or None


class RowT:
    """What a row body receives in a grouped cell: T's methods and attributes, the row's own state."""
    _OWN = ('test', 'dir', 'started', 'notes', 'steps', 'failed_steps', 'leftovers', 'record', '_broken',
            '_broken_asked', '_failed_in_setup', '_cleanups', '_collectors', '_transcript', '_asked', 'shared', 'base',
            'refs_from', '_lock')
    step, check, equal, wait_until, pause, note, unique, broken, cleanup, collector, team = (
        T.step, T.check, T.equal, T.wait_until, T.pause, T.note, T.unique, T.broken, T.cleanup, T.collector, T.team)
    judge = T.judge

    def __init__(self, shared, test, directory, broken=''):
        own = object.__setattr__
        own(self, 'base', shared.base)
        own(self, 'shared', shared)
        own(self, 'test', test)
        directory = Path(directory)
        directory.mkdir(parents=True, exist_ok=True)
        own(self, 'dir', directory)
        for name, value in (('started', time.time()), ('notes', {}), ('steps', []), ('failed_steps', []),
                            ('leftovers', []), ('record', None), ('_broken', broken), ('_broken_asked', False),
                            ('_failed_in_setup', False), ('_cleanups', []), ('_collectors', []), ('_asked', {}),
                            ('refs_from', len(shared.base.support_refs)), ('_lock', threading.Lock())):
            own(self, name, value)
        own(self, '_transcript', open(directory / 'transcript.log', 'a', encoding='utf-8', buffering=1))

    def __getattr__(self, name):
        return getattr(self.base, name)

    def __setattr__(self, name, value):
        (object.__setattr__(self, name, value) if name in self._OWN else setattr(self.base, name, value))

    def log(self, text):
        line = f'{time.strftime("%H:%M:%S", time.gmtime())}Z {self.base.redact(text)}'
        with self._lock:
            self._transcript.write(line + '\n')
        self.base.log(f'[{self.test.id}] {text}')

    @contextlib.contextmanager
    def setup(self, what):
        """Anything raised in here is SETUP-FAIL for this row, and counts as setup time on the cell's clock."""
        self.log(f'setup: {what}')
        self.base._setup_depth += 1
        try:
            yield
        except BaseException:
            self._failed_in_setup = True
            self.steps.append(f'setup: {what}')
            raise
        finally:
            self.base._setup_depth -= 1

    # ---- the fixtures: the cell's, never a claim of the row's own
    def account(self, role='owner'):
        with self.setup(f'the throwaway account {role} (the cell\'s)'):
            return self.shared.account(role, self.test.id)

    def machine(self, account, role='target', platform=None, name=None):
        platform = platform or self.platform
        index = self._asked[(account.ref, platform)] = self._asked.get((account.ref, platform), -1) + 1
        with self.setup(f'the {platform} machine {index + 1} of the account, paired (the cell\'s)'):
            return self.shared.machine(account, platform, index, role, name, self.test.id)

    def device(self, role='target', platform=None, among=None, unused=False):
        raise V.SetupError(f'{self.test.id} claims a fresh machine ({role}) but is classified {plan.kind(self.test.id)} '
                           f'in e2e/core/plan.py: a row that needs its own machine is OWN')

    def browser(self, account=None, name='browser'):
        from e2e.fixtures import browser
        with self.setup('a browser on the cell\'s runner'):
            return browser.open_session(self.base, account, name)

    def once(self, key, make):
        with self.setup(f'the shared {key[0]} (the cell\'s)'):
            return self.shared.once(key, make, self.test.id)

    # ---- the row's end
    def run_cleanups(self):
        while self._cleanups:
            what, action = self._cleanups.pop()
            try:
                action()
            except Exception as problem:
                self.leftovers.append(self.redact(f'{what}: {type(problem).__name__}: {problem}'[:600]))
                self.log(f'LEFT BEHIND {what}: {problem}')

    def evidence(self):
        """What the row's failure left on the cell's machines since the row began (with the cell's collectors, such as the
        browser's screenshots, HAR and console, so a failed row in a passing cell keeps them); the cell's own evidence
        (and the Mac's release) comes with the cell's end."""
        directory = self.dir / 'evidence'
        directory.mkdir(exist_ok=True)
        jobs = [(f'device {device.label}', lambda path, device=device: device.collect(path, self.started))
                for device in self.base.devices] + list(self.base._collectors) + list(self._collectors)  # the cell's: its browser
        try:
            from e2e.fixtures import serverlogs
            jobs.append(('server, edge and relay logs',
                         lambda path: serverlogs.collect(self.base, path, self.started, time.time())))
        except ImportError:
            pass
        self.base._gather(jobs, directory)
        self.base.scrub(directory)

    def write(self, record, final):
        if self.base.notes.get('console_skew'):
            record['console_unverified'] = self.base.notes['console_skew']
        if not final:
            record = dict(record, verdict=V.PROVISIONAL, provisional_verdict=record['verdict'])
        temporary = self.dir / 'result.json.tmp'
        temporary.write_text(json.dumps(record, indent=1, default=str) + '\n')
        temporary.replace(self.dir / 'result.json')


class Alarm:
    """The deadline of the row that runs now: SIGALRM from the watchdog, SIGTERM from the parent. The alarm can be armed
    again for the next row; a SIGTERM ends the whole cell after the row that got it."""

    def __init__(self):
        self.armed, self.terminated = False, False
        signal.signal(signal.SIGALRM, lambda signum, frame: self.fire(signum))
        signal.signal(signal.SIGTERM, lambda signum, frame: self.fire(signum, True))

    def fire(self, signum, terminate=False):
        self.terminated = self.terminated or terminate
        if self.armed:
            self.armed = False  # once: the deadline must not interrupt evidence or cleanup
            raise CellTimeout(f'deadline reached (signal {signum})')

    def arm(self):
        self.armed = not self.terminated

    def disarm(self):
        self.armed = False


def skipped_record(test, platform, copy, run_id, why):
    return {'id': test.id, 'platform': platform, 'copy': copy, 'run': run_id, 'verdict': V.SETUP_FAIL, 'sabotage': '',
            'step': 'the shared fixture', 'reason': why, 'failed_steps': [], 'seconds': 0, 'notes': {},
            'support_refs': [], 'leftovers': [], 'devices': []}


def run_row(shared, alarm, test, directory, run_id, copy, broken):
    """One row on the shared fixture: its verdict, its evidence if it did not pass, its cleanups. -> the record."""
    base = shared.base
    row = RowT(shared, test, directory, broken)
    short = None if shared.broken else row_start_problem(shared, test, _measured())
    if shared.broken or short:
        record = skipped_record(test, base.platform, copy, run_id, shared.broken or short)
        record.update(directory=str(row.dir), started=int(row.started))
        row.write(record, True)
        row._transcript.close()
        return record
    base.timeout_now = test.timeout
    base.clock_epoch = getattr(base, 'clock_epoch', 0) + 1
    base.log(f'=== row {test.id} starts ===')
    alarm.arm()
    error = None
    try:
        test.body(row)
        if row._broken and not row._broken_asked:
            raise V.SetupError(f'sabotage {row._broken!r} was requested but the body never reached it')
    except BaseException as caught:
        error = caught
        row.log('traceback:\n' + ''.join(traceback.format_exception(caught))[-8000:])
    alarm.disarm()
    failed_at = time.time()
    outcome, reason = row.judge(error)
    record = row.record = {'id': test.id, 'platform': base.platform, 'copy': copy, 'run': run_id, 'verdict': outcome,
                           'sabotage': row._broken, 'step': row.steps[0] if row.steps else '', 'reason': reason,
                           'failed_steps': row.failed_steps, 'group': f'{base.test.id}/{base.platform}/{copy}'}
    row.write(record, False)
    blame_lost_runner(base, record, failed_at, error, 'row')
    if record['verdict'] != V.PASS:
        row.evidence()
    row.run_cleanups()
    record.update(seconds=round(time.time() - row.started, 1), started=int(row.started),
                  notes={**base.notes, **row.notes}, leftovers=row.leftovers, directory=str(row.dir),
                  support_refs=base.support_refs[row.refs_from:], devices=[device.label for device in base.devices])
    row.write(record, True)
    row._transcript.close()
    base.log(f'=== row {test.id} ends: {record["verdict"]} ===')
    problem = shared.check()
    if problem and not shared.broken:
        shared.broken = (f'{test.id} left the shared fixture unusable, so the rows after it did not run: {problem}')[:1500]
        base.log(shared.broken)
    return record


def run_group(name, platform, copy, run_id, run_dir, directory, ids, broken=None):
    """The cell process. -> exit code (the worst verdict of its rows and of the cell's own record)."""
    ids = plan.check_order(ids)
    tests = [meta.load(test_id) for test_id in ids]
    base = T(group_test(tests, platform, _measured(), name), platform, run_id, copy, Path(directory))
    base.clock_epoch, base.timeout_now = 0, 0
    shared, alarm = Shared(base, tests), Alarm()
    stop = threading.Event()
    threading.Thread(target=_watchdog, args=(base, stop), daemon=True).start()
    cell = base.record = {'id': cell_id(name), 'group': name, 'platform': platform, 'copy': copy, 'run': run_id, 'verdict': V.PASS,
                          'sabotage': '', 'step': '', 'reason': '', 'failed_steps': [], 'rows': ids}
    base._write(cell)
    records, error = [], None
    alarm.arm()
    try:
        shared.prepare()
    except BaseException as caught:
        error = caught
        base.log('traceback:\n' + ''.join(traceback.format_exception(caught))[-8000:])
    alarm.disarm()
    if error is not None:
        cell.update(verdict=V.SETUP_FAIL, step=base.steps[0] if base.steps else 'the shared fixture',
                    reason=base.redact(f'{type(error).__name__}: {error}'[:1500]))
        shared.broken = f'the shared fixture of the cell could not be set up: {cell["reason"]}'
        base._write(cell)
    for test_id, test in zip(ids, tests):
        if alarm.terminated and not shared.broken:
            shared.broken = 'the cell was stopped (SIGTERM) before this row ran'
        records.append(run_row(shared, alarm, test, row_directory(run_dir, test_id, platform, copy), run_id, copy,
                               (broken or {}).get(test_id, '')))
    stop.set()
    _finish(base, cell, shared)
    verdicts = [cell['verdict']] + [record['verdict'] for record in records]
    return V.EXIT[V.worst(verdicts)] if records else V.EXIT[cell['verdict']]


def _measured():
    try:
        return durations.load()
    except (OSError, ValueError):
        return None


def _finish(base, cell, shared):
    """The cell's own end: evidence if it is not PASS, every cleanup (uninstall checks, hosts, account), its record."""
    base.free_vms(keep=base.last_host and base.last_host.vm, early=True)
    if cell['verdict'] != V.PASS:
        base.evidence()
    base.run_cleanups()
    base.free_vms()
    cell.update(seconds=round(time.time() - base.started, 1), started=int(base.started), notes=base.notes,
                support_refs=base.support_refs, leftovers=base.leftovers, directory=str(base.dir),
                devices=[device.label for device in base.devices])
    if shared.broken and cell['verdict'] == V.PASS:
        cell['note'] = shared.broken
    base._final = True
    base._write(cell)
    base._transcript.close()
