"""`t`, the one object a test body receives.

It owns the phase (setup or test), the transcript, the cleanup stack, the devices and accounts the cell claimed,
and the evidence taken when the cell does not pass. Everything written to disk goes through the redactor.
"""
import contextlib
import dataclasses
import json
import re
import secrets
import threading
import time
import traceback

from e2e.core import verdict as V
from e2e.core.redact import Redactor

# the reference every user-facing failure prints (shared/supportref): the key into GlitchTip and the server logs
SUPPORT_REF = re.compile(r'support_[0-9a-f]{8}-[0-9a-f-]{27}')

RUNNER_WAIT = 2400  # seconds one cell may spend waiting for free runners, shared by all its claims


class RunnerWait:
    """A cell that needs several runners waits for them out of one budget. Waiting is neither setup nor test time, and
    when the budget ends before the cell has every runner it is SETUP-FAIL and frees what it holds."""

    def __init__(self, seconds=RUNNER_WAIT):
        self.left = seconds
        self.waiting = False

    def idle(self, seconds):
        self.waiting = True
        try:
            time.sleep(seconds)
        finally:
            self.waiting = False
            self.left -= seconds


@dataclasses.dataclass
class MacHold:
    name: str              # the runner
    device: object
    release: object        # its entry on the cleanup stack
    collectors: int        # how many collectors there were when it was claimed: later ones may need the Mac
    freed: bool = False


class T:
    def __init__(self, test, platform, run_id, copy, directory, broken=''):
        self.test, self.platform, self.run_id, self.copy = test, platform, run_id, copy
        self.dir = directory
        self.dir.mkdir(parents=True, exist_ok=True)
        self.redact = Redactor()
        self.started = time.time()
        self.devices = []
        self.runner_wait = RunnerWait()
        self.notes = {}
        self.support_refs = []
        self.leftovers = []
        self.steps = []
        self._broken = broken
        self._broken_asked = False
        self._setup_depth = 0
        self._failed_in_setup = False
        self.failed_steps = []
        self._cleanups = []
        self._collectors = []
        self._runners = []
        self.mac = None  # the MacHold once the cell has its Mac: no host is claimed after it (fixtures/devices.acquire)
        self._before_mac_free = lambda: None
        self.record = None  # the result record, from the moment the verdict exists
        self._lock = threading.Lock()
        self._transcript = open(self.dir / 'transcript.log', 'a', encoding='utf-8', buffering=1)
        # short, lowercase, unique per cell: used in machine names, account aliases and URLs
        self.tag = secrets.token_hex(3)

    # ---- transcript
    def log(self, text):
        line = f'{time.strftime("%H:%M:%S", time.gmtime())}Z {self.redact(text)}'
        with self._lock:
            self._transcript.write(line + '\n')

    def command(self, where, result):
        """Every command every device runs lands here (bounded per command)."""
        # redacted before it is cut: a secret lying across the cut would not be recognised afterwards
        out, err = self.redact(result.stdout)[-6000:], self.redact(result.stderr)[-3000:]
        self.log(f'[{where}] $ {result.command[:2000]}\n  exit={result.code} {result.seconds:.1f}s'
                 + (f'\n  stdout: {out.rstrip()}' if out.strip() else '')
                 + (f'\n  stderr: {err.rstrip()}' if err.strip() else ''))
        for ref in SUPPORT_REF.findall(out + '\n' + err):
            if ref not in self.support_refs:
                self.support_refs.append(ref)

    def secret(self, value):
        return self.redact.add(value)

    def note(self, key, value):
        """A fact worth having in the result (build SHA, machine ids, URLs under test)."""
        self.notes[key] = self.redact(value) if isinstance(value, str) else value
        self.log(f'note {key}={value}')

    # ---- phases
    @contextlib.contextmanager
    def setup(self, what):
        """Anything raised in here is SETUP-FAIL."""
        self.log(f'setup: {what}')
        self._setup_depth += 1
        try:
            yield
        except BaseException:
            self._failed_in_setup = True
            self.steps.append(f'setup: {what}')
            raise
        finally:
            self._setup_depth -= 1

    @contextlib.contextmanager
    def step(self, what, independent=False):
        """Names the part of the row being asserted; the failing step is reported.

        independent=True: nothing later in the body builds on this step, so its failure is recorded and the body goes
        on, to find every bug in one run. The cell still ends FAIL. A SetupError, anything raised in setup and the
        deadline still stop the body."""
        self.log(f'step: {what}')
        try:
            yield
        except BaseException as problem:
            self.steps.append(what)
            if not independent or not isinstance(problem, Exception) or isinstance(problem, V.SetupError) \
                    or self._failed_in_setup:
                raise
            self.log('traceback:\n' + ''.join(traceback.format_exception(problem))[-8000:])
            reason = self.redact(f'{type(problem).__name__}: {problem}'[:2000])
            self.failed_steps.append({'step': what, 'reason': reason})
            self.log(f'step failed, going on: {what}')

    # ---- assertions
    def check(self, condition, message):
        if not condition:
            raise V.CheckFailed(message)
        return condition

    def equal(self, got, want, what):
        self.check(got == want, f'{what}: got {got!r}, want {want!r}')

    def wait_until(self, probe, timeout, what, interval=1.0, error=V.CheckFailed):
        """The only way to wait. probe() returns a truthy value when done; an AssertionError from it is retried."""
        deadline, last = time.monotonic() + timeout, ''
        while True:
            try:
                value = probe()
                if value:
                    return value
                last = repr(value)
            except AssertionError as problem:
                last = str(problem)[-1500:]
            if time.monotonic() >= deadline:
                raise error(f'not within {timeout}s: {what}; last: {last}')
            time.sleep(interval)

    def pause(self, seconds, why):
        """A fixed wait that the behaviour itself requires (an idle timeout, a negative check). Say why."""
        self.log(f'pause {seconds}s: {why}')
        time.sleep(seconds)

    # ---- proof that the test can fail
    def broken(self, name):
        """True when this run sabotages `name`. The body then breaks the asserted product condition."""
        if name not in self.test.breaks:
            raise V.SetupError(f'{self.test.id} does not declare the sabotage switch {name!r}')
        if name != self._broken:
            return False
        self._broken_asked = True
        self.log(f'SABOTAGE {name}: {self.test.breaks[name]}')
        return True

    # ---- names
    def unique(self, prefix='gp'):
        return f'{prefix}-{self.tag}-{secrets.token_hex(2)}'

    # ---- fixtures (imported late: core does not depend on them)
    def device(self, role='target', platform=None):
        """A fresh machine of this cell's platform (or `platform`), nothing installed."""
        from e2e.fixtures import devices
        with self.setup(f'claim a fresh {platform or self.platform} device for {role}'):
            device = devices.acquire(self, role, platform or self.platform)
        return device

    def account(self, role='owner'):
        """A fresh throwaway account, signed up and verified for this cell."""
        from e2e.fixtures import accounts
        with self.setup(f'create the throwaway account {role}'):
            account = accounts.create(self, role)
        return account

    def machine(self, account, role='target', platform=None, name=None):
        """A fresh device with pb (the build under test) installed, paired to `account` and online."""
        from e2e.fixtures import devices
        device = self.device(role, platform)
        with self.setup(f'install, pair and bring online {role}'):
            devices.provision(self, device, account, name or self.unique(role[:6]))
        return device

    def browser(self, account=None, name='browser'):
        from e2e.fixtures import browser
        with self.setup('start a browser'):
            session = browser.open_session(self, account, name)
        return session

    # ---- the cell's runners
    def watch_runner(self, watch):
        """watch.gone(failed_at) -> why a claimed runner is gone, or None (fixtures/pool.RunnerWatch)."""
        self._runners.append(watch)

    def lost_runner(self, failed_at):
        """Why one of the cell's claimed runners is provably gone, or None."""
        for watch in self._runners:
            try:
                why = watch.gone(failed_at)
            except Exception as problem:  # no proof: the verdict stands
                self.log(f'could not check a runner: {type(problem).__name__}: {problem}')
                continue
            if why:
                return why
        return None

    def _blame_lost_runner(self, record, failed_at):
        """FAIL becomes SETUP-FAIL only on proof that a claimed runner is gone: the cell then had no fair chance. The
        original failure stays in the reason and in failed_steps."""
        why = self.lost_runner(failed_at) if record['verdict'] == V.FAIL else None
        if not why:
            return
        why = self.redact(why)
        record.update(verdict=V.SETUP_FAIL, runner_gone=why,
                      reason=f'runner gone: {why}. The failure the cell had: {record["reason"]}')
        self.log(f'verdict FAIL -> SETUP-FAIL, runner gone: {why}')
        self._write(record)

    # ---- the cell's Mac: scarce, so claimed last and freed first
    def hold_mac(self, name, device, release):
        self.mac = MacHold(name, device, release, len(self._collectors))

    def free_mac(self):
        """Run the cleanups down to and including the Mac's release. They are the newest ones, so the order of the
        stack does not change; the cell's other hosts stay held."""
        while self.mac and not self.mac.freed and self._cleanups:
            what, action = self._cleanups.pop()
            self.mac.freed = action is self.mac.release
            self._clean(what, action)

    def cleanup_failure(self, step, reason):
        """A product failure that only cleanup can find: a cell that passed is FAIL at `step`, a failed one gets it
        as one more failed step. A SETUP-FAIL cell stays what it is."""
        reason = self.redact(reason)[:2000]
        record = self.record
        # `unverified`: SETUP-FAIL only because an earlier cleanup check could not be made; a proven failure wins
        if record is None or (record['verdict'] == V.SETUP_FAIL and not record.get('unverified')):
            self.note(f'not judged: {step}', reason)
            return
        self.failed_steps.append({'step': step, 'reason': reason})
        self.log(f'step failed in cleanup: {step}: {reason}')
        if record['verdict'] == V.FAIL:
            record['reason'] = f'{record["reason"]} | [{step}] {reason[:700]}'
        else:
            earlier = f' | also: {record["reason"][:700]}' if record.pop('unverified', False) else ''
            record.update(verdict=V.FAIL, step=step, reason=f'1 step(s) failed: [{step}] {reason[:700]}{earlier}')
        self._write(record)  # at once: the cell may not get through the rest of its cleanup

    def cleanup_unverified(self, step, why):
        """A check cleanup owes the row could not be made: a cell that passed is SETUP-FAIL, never an unchecked PASS.
        A FAIL stays FAIL."""
        record = self.record
        if record is None or record['verdict'] != V.PASS:
            return
        record.update(verdict=V.SETUP_FAIL, unverified=True, step=step,
                      reason=f'[{step}] could not be checked: {self.redact(why)[:700]}')
        self.log(f'verdict PASS -> SETUP-FAIL, not checked: {step}: {why}')
        self._write(record)

    # ---- cleanup and evidence
    def cleanup(self, action, what):
        self._cleanups.append((what, action))

    def runs_before(self, first, second):
        """True when both are registered cleanups and `first` already runs before `second`."""
        at = {wanted: index for index, (_, action) in enumerate(self._cleanups)
              for wanted in (first, second) if action == wanted}
        return first in at and second in at and at[first] > at[second]

    def collector(self, what, action):
        """action(directory) writes extra evidence when the cell does not pass; runs before any cleanup, except that
        in a cell with a Mac one registered before the Mac was claimed runs after the Mac is freed."""
        self._collectors.append((what, action))

    def evidence(self):
        directory = self.dir / 'evidence'
        directory.mkdir(exist_ok=True)
        def of(device):
            return f'device {device.label}', lambda path: device.collect(path, self.started)

        mac = self.mac
        if mac:  # what needs the Mac first, then free it: nothing else here needs it held
            self._gather([of(mac.device)] + self._collectors[mac.collectors:], directory)
            self._before_mac_free()
            self.free_mac()
        jobs = [of(device) for device in self.devices if not mac or device is not mac.device]
        jobs += self._collectors[:mac.collectors] if mac else self._collectors
        try:
            from e2e.fixtures import serverlogs
            jobs.append(('server, edge and relay logs',
                         lambda path: serverlogs.collect(self, path, self.started, time.time())))
        except ImportError as problem:
            self.log(f'evidence: no server log collector: {problem}')
        self._gather(jobs, directory)
        self.scrub(directory)

    def _gather(self, jobs, directory):
        for what, action in jobs:
            try:
                action(directory)
            except Exception as problem:  # evidence must never hide the verdict
                self.log(f'evidence: {what} failed: {type(problem).__name__}: {problem}')

    def scrub(self, directory):
        """Redact every text file a collector wrote, whatever wrote it."""
        for path in directory.rglob('*'):
            if path.is_file() and path.suffix.lower() not in ('.png', '.jpg', '.webp', '.zip', '.gz', '.bin'):
                text = path.read_text(encoding='utf-8', errors='replace')
                path.write_text(self.redact(text), encoding='utf-8')

    def run_cleanups(self):
        while self._cleanups:
            self._clean(*self._cleanups.pop())

    def _clean(self, what, action):
        try:
            action()
        except Exception as problem:
            self.leftovers.append(self.redact(f'{what}: {type(problem).__name__}: {problem}'[:600]))
            self.log(f'LEFT BEHIND {what}: {problem}')

    # ---- the one run
    def execute(self):
        """Run the body, take evidence if it did not pass, clean up, and return the result record."""
        error = None
        try:
            self.test.body(self)
            if self._broken and not self._broken_asked:
                raise V.SetupError(f'sabotage {self._broken!r} was requested but the body never reached it')
        except BaseException as caught:  # includes the timeout signal
            error = caught
            self.log('traceback:\n' + ''.join(traceback.format_exception(caught))[-8000:])
        failed_at = time.time()
        outcome = V.classify(error, self._failed_in_setup)
        reason = '' if error is None else self.redact(f'{type(error).__name__}: {error}'[:2000])
        if self.failed_steps:  # a product assertion failed, whatever happened afterwards
            outcome = V.FAIL
            reasons = [f'[{failed["step"]}] {failed["reason"][:700]}' for failed in self.failed_steps]
            if error is not None and (not reason or reason != self.failed_steps[-1]['reason']):
                reasons.append(f'then the body stopped: {reason[:700]}')
            reason = f'{len(self.failed_steps)} step(s) failed: ' + ' | '.join(reasons)
        record = self.record = {
            'id': self.test.id, 'platform': self.platform, 'copy': self.copy, 'run': self.run_id,
            'verdict': outcome, 'sabotage': self._broken,
            'step': self.steps[0] if self.steps else '',
            'reason': reason, 'failed_steps': self.failed_steps,
        }
        self._write(record)  # a verdict survives even if evidence or cleanup hangs
        self._blame_lost_runner(record, failed_at)
        if record['verdict'] != V.PASS:
            # a dead Mac has to be asked about while it is still locked: once freed, the board forgets it
            self._before_mac_free = lambda: self._blame_lost_runner(record, failed_at)
            self.evidence()
            self._blame_lost_runner(record, failed_at)  # again, before cleanup frees them: the board may have lagged
        self.run_cleanups()
        record.update(seconds=round(time.time() - self.started, 1), started=int(self.started), notes=self.notes,
                      support_refs=self.support_refs, leftovers=self.leftovers, directory=str(self.dir),
                      devices=[device.label for device in self.devices])
        self._write(record)
        self._transcript.close()
        return record

    def _write(self, record):
        temporary = self.dir / 'result.json.tmp'
        temporary.write_text(json.dumps(record, indent=1, default=str) + '\n')
        temporary.replace(self.dir / 'result.json')
