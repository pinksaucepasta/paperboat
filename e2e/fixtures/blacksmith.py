"""Blacksmith macOS, Windows and Linux VMs on demand: paid by the minute.

`runner take --blacksmith macos|windows|linux` starts one and `runner free NAME` destroys it. pool.claim_prepared asks for
one only after no free host of that OS was usable for the claim, once per claim, and fixtures/devices.py claims such a
host last. Linux hosts are reserved together before a cell starts (fixtures/hostbudget.py), which asks for one VM per
host that no pool host could be (only when E2E_BLACKSMITH_MAX is set: a Linux VM is never a default). From then on:

- SIGTERM and the cell's deadline wait while a VM is being taken or freed, so neither is left half done;
- the VM is freed on every way out of the cell, before the cell's other hosts, and a free that is not confirmed is
  tried again;
- if the cell process dies, the run's own process frees what the cell's blacksmith.json still lists;
- the backstop, when all of that fails: the VM ends by itself after 20 minutes without an SSH session.

Every take, and how it ended, is in the cell's result.json under `blacksmith`.

E2E_BLACKSMITH_MAX    VMs one run may hold at a time, of every OS (default 31 for macOS and Windows; 0 turns the
                      feature off; Linux VMs are asked for only when it is set)
E2E_BLACKSMITH_TOOL   the runner tool for take, renew and free (default ~/bin/runner). Never E2E_RUNNER_TOOL: a
                      wrapper that tries a failed command again could start a second paid VM.
"""
import contextlib
import fcntl
import json
import math
import os
from pathlib import Path
import re
import signal
import subprocess
import tempfile
import threading
import time

from e2e.core import config, platforms as P, verdict as V
from e2e.fixtures import pool

KIND = {P.MACOS: 'macos', P.WINDOWS: 'windows'}  # the platforms whose one machine is claimed on demand
KINDS = dict(KIND, **{P.LINUX: 'linux'})
PREFIX = {'macos': 'macpool', 'windows': 'winpool', 'linux': 'linuxpool'}
DEFAULT_MAX = 31  # the Blacksmith-only slots: winpool 15-30 and macpool 16-30 (tools/device-smoke/*pool.sh ONDEMAND_SLOTS)
MAX_RUN_MINUTES = 155    # the most `runner take --min` accepts: a Blacksmith lease is at most 3 h
TAKE_TIMEOUT = 2400      # one take, queued behind the other cells' takes (the tool starts one VM at a time, ~35 s each); the
                         # tool itself waits 240 s for SSH after its start lock, which it gives up on after 600 s
QUEUED = 'start lock held for'  # what the pool script dies with after waiting 600 s for that lock: it started nothing
ABORT_GRACE = 150        # what a take cut off at TAKE_TIMEOUT gets to destroy its VM
FREE_TIMEOUT = 300
RENEW_TIMEOUT = 150
FREE_PATIENCE = 300      # an unconfirmed free is tried again this long, and FREE_ATTEMPTS times at least
FREE_ATTEMPTS = 3
FREE_RETRY = 15
IDLE_END = 20 * 60 + 120  # a VM nobody logs in to any more is gone after this
SPEND_FILE = 'blacksmith.json'
LOUD = 'BLACKSMITH VM MAY STILL BE RUNNING AND BILLING'
HELD_SIGNALS = (signal.SIGTERM, signal.SIGINT, signal.SIGALRM)


def limit():
    text = os.environ.get('E2E_BLACKSMITH_MAX', '').strip()
    if not text:
        return DEFAULT_MAX
    if not re.fullmatch(r'[0-9]{1,2}', text):
        raise V.SetupError('E2E_BLACKSMITH_MAX must be a number from 0 (off) to 99')
    return int(text)


def linux_allowed():
    """May a reservation of Linux hosts ask for paid VMs? Only when the run's cap is set on purpose and not 0."""
    return bool(os.environ.get('E2E_BLACKSMITH_MAX', '').strip()) and limit() > 0


def tool():
    return Path(os.environ.get('E2E_BLACKSMITH_TOOL') or Path.home() / 'bin' / 'runner')


@contextlib.contextmanager
def signals_held():
    """SIGTERM, SIGINT and the deadline wait until the block ends; then the first of them is delivered. Only the main
    thread receives signals, so elsewhere there is nothing to hold."""
    if threading.current_thread() is not threading.main_thread():
        yield
        return
    arrived, previous = [], {}
    for number in HELD_SIGNALS:
        previous[number] = signal.signal(number, lambda got, frame: arrived.append(got))
    try:
        yield
    finally:
        for number, handler in previous.items():
            signal.signal(number, handler)
        if arrived:
            handler = previous[arrived[0]]
            if callable(handler):
                handler(arrived[0], None)
            elif handler == signal.SIG_DFL:
                os.kill(os.getpid(), arrived[0])


def _group_alive(process):
    process.poll()  # a zombie still counts as a member
    try:
        os.killpg(process.pid, 0)
    except ProcessLookupError:
        return False
    return True


def call(arguments, timeout):
    """(exit code, stdout, stderr) of the runner tool; the code is None when it did not finish in time. It runs in a
    process group of its own: a signal meant for the cell never reaches it, and one that is too slow is told to stop as
    a group, so the pool script under it destroys the VM it was starting. It runs in the harness's own checkout: the
    pool script asks `gh` about "this repository", and from outside one it refuses to start a VM."""
    with tempfile.TemporaryFile() as out, tempfile.TemporaryFile() as err:  # not pipes: a child may outlive the tool
        try:
            process = subprocess.Popen([str(tool()), *arguments], cwd=config.REPO, stdin=subprocess.DEVNULL,
                                       stdout=out, stderr=err, start_new_session=True)
        except OSError as problem:
            return 127, '', f'cannot run the runner tool: {type(problem).__name__}'
        try:
            code = process.wait(timeout)
        except subprocess.TimeoutExpired:
            code = None
            with contextlib.suppress(ProcessLookupError):
                os.killpg(process.pid, signal.SIGTERM)
            deadline = time.monotonic() + ABORT_GRACE
            while _group_alive(process) and time.monotonic() < deadline:
                time.sleep(0.2)
            with contextlib.suppress(ProcessLookupError):
                os.killpg(process.pid, signal.SIGKILL)
            process.wait()
        out.seek(0)
        err.seek(0)
        return code, out.read().decode(errors='replace'), err.read().decode(errors='replace')


def owner(name):
    """The purpose on `name`'s lock, or None when it has none."""
    try:
        return (pool.LOCKS / name / 'owner').read_text().strip()
    except OSError:
        return None


def dispatch_mark(name):
    """The pool script's on-demand mark of this slot: written when it starts a Blacksmith VM there, emptied when it has
    destroyed it. (Not the .lease note: the pool's keep loop rewrites that one while a runner is up.)"""
    kind, _, slot = name.rpartition('-')
    try:
        return (pool.SSH_DIR / f'{kind}-claims' / f'{slot}.ondemand').read_text().strip()
    except OSError:
        return ''


def free_vm(name, mark, purpose, log=lambda text: None):
    """(confirmed, detail, retryable). `runner free` until it says the VM is destroyed: exit 5 (the board is busy) and
    7 (the VM may still run, and the lock is gone) and anything unexpected are tried again. Another holder's VM is left
    alone: exit 3 (another thread), or a lock with another purpose (the cells of a run share one thread, so the tool
    cannot tell them apart). A free that did not answer 0 but left the slot's mark empty is confirmed: the pool script
    empties it only after destroying the VM, so there is nothing to retry. PB_BOARD_HELD is never set."""
    deadline, attempt, code, tail = time.monotonic() + FREE_PATIENCE, 0, None, ''
    while True:
        if owner(name) not in (None, purpose):
            return False, f'the lock on {name} is another holder\'s: not freed', False
        if mark and dispatch_mark(name) not in ('', mark):  # another VM was started on the slot since ours
            return False, (f'slot {name} has a newer Blacksmith VM after {attempt} attempt(s): not freeing it, that '
                           f'would destroy the new one; the last answer for ours was exit {code}'), False
        if attempt:
            log(f'runner free {name}: exit {code}, trying again (attempt {attempt + 1})')
        attempt += 1
        code, _, err = call(['free', name], FREE_TIMEOUT)
        tail = err.strip()[-300:]
        if code == 0:
            return True, f'freed (attempt {attempt})', False
        if code == 3:
            return False, f'another thread holds {name} (runner free exit 3), nothing was done', False
        if mark and dispatch_mark(name) == '':  # the pool script empties the mark only once it destroyed the VM
            return True, f'destroyed (runner free exit {code}, but the pool\'s on-demand mark of {name} is empty)', False
        if attempt >= FREE_ATTEMPTS and time.monotonic() >= deadline:
            return False, f'not confirmed after {attempt} attempts, last exit {code}: {tail}', True
        time.sleep(FREE_RETRY)


class Slot:
    """One of the run's E2E_BLACKSMITH_MAX places, shared by its cell processes: a file lock, which a dying process
    drops, over a time until which a VM that was not confirmed destroyed may still be running."""

    def __init__(self, handle):
        self.handle = handle

    @classmethod
    def take(cls, directory, count):
        directory.mkdir(parents=True, exist_ok=True)
        for number in range(count):
            handle = open(directory / f'slot-{number}', 'a+', encoding='ascii')
            try:
                fcntl.flock(handle, fcntl.LOCK_EX | fcntl.LOCK_NB)
            except BlockingIOError:
                handle.close()
                continue
            handle.seek(0)
            try:
                busy_until = float(handle.read().strip() or 0)
            except ValueError:
                busy_until = 0
            if busy_until > time.time():
                handle.close()
                continue
            slot = cls(handle)
            slot.still_running()
            return slot
        return None

    def still_running(self):
        if not self.handle.closed:
            self.handle.seek(0)
            self.handle.truncate()
            self.handle.write(f'{int(time.time() + IDLE_END)}\n')
            self.handle.flush()

    def close(self, destroyed):
        if self.handle.closed:
            return
        if destroyed:
            self.handle.seek(0)
            self.handle.truncate()
        else:
            self.still_running()
        self.handle.close()


def save(directory, entries):
    temporary = Path(directory) / f'{SPEND_FILE}.tmp'
    temporary.write_text(json.dumps(entries, indent=1) + '\n', encoding='utf-8')
    temporary.replace(Path(directory) / SPEND_FILE)


def settle(entry, confirmed, detail, retryable=False, state='freed'):
    """How one take ended: `state` when it is confirmed that no VM of it runs, else unconfirmed, which is loud."""
    entry.update(state=state if confirmed else 'unconfirmed', detail=detail[:600], retryable=retryable,
                 minutes=round((time.time() - entry['taken_at']) / 60, 1))


def loud(entry):
    return (f'{LOUD}: {entry["host"] or "a " + entry["os"] + " VM"} after {entry["minutes"]} min: {entry["detail"]}. '
            'Check `runner board`; run `runner free NAME` for your own VM. It ends by itself after 20 idle minutes.')


class VM(pool.Claim):
    deferred = False  # a reserved Linux host: freed by the cleanup of its reservation or of its device, not first
    """The claim of a Blacksmith VM. release() destroys it, once, and never raises for a free that was not confirmed:
    that goes into the cell's leftovers and spend record, loudly."""

    def __init__(self, t, name, purpose, entry, slot):
        self.t, self.entry, self.slot, self.done = t, entry, slot, False
        self._releasing = threading.RLock()
        super().__init__(name, purpose, t.log)

    def runner(self, *arguments):
        code, out, err = call(list(arguments), RENEW_TIMEOUT)
        if code == 0:
            self.slot.still_running()
        return subprocess.CompletedProcess(arguments, 1 if code is None else code, out, err)

    def release(self):
        with self._releasing:
            if self.done:
                return
            with signals_held():
                self._stop.set()  # first: a renewal logs in to the VM, which keeps it alive
                self._thread.join(30)
                try:
                    outcome = free_vm(self.name, self.entry['mark'], self.purpose, self.log)
                except Exception as problem:
                    outcome = (False, f'the free broke: {type(problem).__name__}: {problem}', True)
                self.done = True
                settle(self.entry, *outcome)
                self.slot.close(destroyed=outcome[0])
                record(self.t, self.entry)


def record(t, entry):
    """Write down how a take ended: the transcript, blacksmith.json, and for an unconfirmed one the leftovers."""
    if entry['state'] == 'unconfirmed':
        message = t.redact(loud(entry))
        t.leftovers.append(message)
        t.log(message)
        print(message, flush=True)
    else:
        t.log(f'Blacksmith {entry["host"] or entry["os"]}: {entry["state"]} after {entry["minutes"]} min: '
              f'{entry["detail"]}')
    save(t.dir, t.blacksmith)


def run_directory(t):
    return Path(os.environ.get('E2E_RUN_DIR') or t.dir.parent)


STARTED = re.compile(r'waiting for SSH on the Blacksmith runner ((?:mac|win|linux)pool-[0-9]+)')


def after_failed_take(code, err, purpose, kind):
    """(names, nothing_runs): the VMs a take that did not succeed may have left running, and whether it is certain that
    it left none. The VMs are one locked for our purpose, and the one the pool script said it was waiting for, unless
    it then said it cancelled it (freeing a cancelled slot again could destroy the VM another lane asked for on it
    since)."""
    if code in (2, 127):  # nothing was requested: wrong usage, or the tool never ran
        return [], True
    if code == 1 and QUEUED in err and not STARTED.findall(err):  # it never got to ask for a VM
        return [], True
    names = []
    try:
        prefix = PREFIX[kind] + '-'
        names = sorted(path.name for path in pool.LOCKS.iterdir()
                       if path.name.startswith(prefix) and owner(path.name) == purpose)
    except OSError:
        pass
    unsure = 'could not make sure' in err  # the pool script's words when a cancel failed
    started = STARTED.findall(err)
    cancelled = [name for name in started
                 if not unsure and (f'{name}: cancelled run' in err or (code == 3 and 'did not answer within' in err))]
    for name in started:
        if name not in names and name not in cancelled and (unsure or code != 3):
            names.append(name)
    nothing = not names and not unsure and (code == 3 or bool(started) and len(cancelled) == len(started))
    return names, nothing


class OnDemand:
    """One claim's right to ask for one Blacksmith VM (the `on_demand` of pool's claim loop). One try only: every
    attempt may cost money."""

    def __init__(self, t, platform, need, purpose):
        self.t, self.kind, self.need, self.purpose = t, KINDS[platform], need, purpose
        self.used = False
        self.why = ''

    def _no(self, why, again=False):
        if why != self.why:
            self.t.log(f'no Blacksmith {self.kind} VM: {why}')
        self.why, self.used = why, not again
        return None

    def take(self):
        """A VM claim, or None: off, already tried, the run holds as many as it may (asked again later), or the take
        failed."""
        if self.used:
            return None
        count = limit()
        if not count:
            return self._no('E2E_BLACKSMITH_MAX is 0')
        minutes = math.ceil(self.need / 60)
        if minutes > MAX_RUN_MINUTES:
            return self._no(f'the cell needs {minutes} min, a Blacksmith lease covers {MAX_RUN_MINUTES}')
        with signals_held():  # nothing interrupts until the VM, and the run's place for it, have an owner
            slot = Slot.take(run_directory(self.t) / 'blacksmith-slots', count)
            if not slot:
                return self._no(f'the run already holds its {count} (E2E_BLACKSMITH_MAX)', again=True)
            self.used = True
            with self.t.runner_wait.spending():
                return self._take(minutes, slot)

    def _take(self, minutes, slot):
        t = self.t
        entry = {'os': self.kind, 'host': None, 'purpose': self.purpose, 'mark': '', 'taken_at': int(time.time()),
                 'take_exit': None, 'state': 'taking', 'minutes': None, 'detail': '', 'retryable': True}
        t.blacksmith.append(entry)
        save(t.dir, t.blacksmith)
        t.log(f'taking a paid Blacksmith {self.kind} VM: no free host was usable')
        deadline = time.monotonic() + TAKE_TIMEOUT
        while True:  # the tool's start lock is queued for by every cell: its 600 s give-up starts nothing, so ask again
            code, out, err = call(['take', '--min', str(minutes), '--blacksmith', self.kind, self.purpose],
                                  max(1, deadline - time.monotonic()))
            if not (code == 1 and QUEUED in err and not STARTED.findall(err)) or time.monotonic() >= deadline - 60:
                break
            t.log(f'runner take --blacksmith {self.kind}: its start lock was busy, nothing started; asking again')
        entry['take_exit'] = code
        t.log(f'runner take --blacksmith {self.kind}: exit {code}: {err.strip()[-800:]}')
        prefix = PREFIX[self.kind]
        lines = out.strip().splitlines()
        name = lines[-1].strip() if lines else ''
        if code == 0 and re.fullmatch(prefix + r'-[0-9]+', name):
            entry.update(host=name, state='held', mark=dispatch_mark(name))
            vm = VM(t, name, self.purpose, entry, slot)
            t.vms.append(vm)
            save(t.dir, t.blacksmith)
            t.log(f'holding the Blacksmith VM {name}')
            return vm
        why = f'runner take exit {code}' if code != 0 else 'runner take said ok but named no runner'
        left, nothing_runs = after_failed_take(code, err, self.purpose, self.kind)
        destroyed = nothing_runs
        if left:
            outcomes = {}
            for left_name in left:
                entry['host'] = left_name
                outcomes[left_name] = free_vm(left_name, dispatch_mark(left_name), self.purpose, t.log)
            bad = [name for name, outcome in outcomes.items() if not outcome[0]]
            destroyed = not bad
            entry['host'] = (bad or left)[0]
            settle(entry, destroyed, f'{why}; ' + '; '.join(f'{name}: {outcome[1]}' for name, outcome in outcomes.items()),
                   any(outcomes[name][2] for name in bad))
        elif nothing_runs:
            settle(entry, True, f'{why}: no VM is running', state='not started')
        else:
            settle(entry, False, f'{why} and no runner is known to free: one may have been started', True)
        record(t, entry)
        slot.close(destroyed=destroyed)
        self.why = why
        return None


def sweep(directory, log=lambda text: None):
    """For the run's process, after a cell process ended: free what its blacksmith.json does not show destroyed, as a
    killed cell cannot. -> the entries, or [] when the cell took none."""
    try:
        entries = json.loads((Path(directory) / SPEND_FILE).read_text(encoding='utf-8'))
    except FileNotFoundError:
        return []
    except (OSError, ValueError):
        log(f'{LOUD}: {SPEND_FILE} in {directory} cannot be read')
        return []
    changed = False
    for entry in entries:
        if entry['state'] in ('freed', 'not started') or not entry.get('retryable'):
            continue
        name = entry['host']
        if not name:  # the cell died inside the take: the tool may have locked it since
            found, _ = after_failed_take(None, '', entry['purpose'], entry['os'])
            name = entry['host'] = found[0] if found else None
        if not name:
            settle(entry, False, 'the cell ended during the take: a VM may have been started', True)
        else:
            log(f'the cell left the Blacksmith VM {name}: freeing it')
            outcome = free_vm(name, entry['mark'] or dispatch_mark(name), entry['purpose'], log)
            settle(entry, outcome[0], f'freed by the run after the cell ended; {outcome[1]}', outcome[2])
        changed = True
    if changed:
        save(directory, entries)
    return entries
