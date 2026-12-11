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

Browser hosts are shared: one serves up to E2E_BROWSER_SLOTS cells (1: a host per cell, as devices are), each in its own
private directory (fixtures/browser.py). The host has one runner lock, so nobody else gets it as a device or builder;
the state file lists its users. A cell's reservation counts a slot: it joins a host with a free one, and takes a new
host only when there is none. The lock is renewed while any user lives and freed by the last to leave, by whoever
finds that every other one died. `runner free` obeys only the session that locked the host, and the cells of one host
may come from different parents and agent sessions: so these locks, and no others, are taken, renewed and freed under
one session of the harness's own (SLOT_SESSION). A host takes no new cell once its lease is too short for it.
"""
import contextlib
import fcntl
import json
import os
from pathlib import Path
import secrets
import threading
import time

from e2e.core import platforms as P, verdict as V
from e2e.fixtures import blacksmith, durations, modal_host, pool, warm
from e2e.platforms import guard

LINUX = P.LINUX_POOL
POLL = 30
PAID_RETRY = 300        # after a paid VM could not be had or was rejected, none is asked for again this long
PRIORITY_AFTER = 600
STALE = 600             # a queue entry nobody has refreshed (its cell is stuck or its pid was reused)
FORGET_REJECTED = 900   # a host that did not answer is tried again after this
SLOT_SESSION = 'e2e-golden-browser-slots'
BROWSER_SLOTS = 4
SMALL_HOST_SLOTS = 2
FULL_SLOTS_MEMORY_KB = 7_500_000  # MemTotal: an "8 GB" VM reports about 8,070,000 kB, a "4 GB" one 3,950,000


# Packed machines (plan.cell_env sets E2E_MACHINES for a cell whose rows allow it): the cell's Linux machines are
# containers on a pool host it shares with other cells, each machine taking this many of the host's units.
UNITS = {'plain': 1, 'systemd': 2}   # a stock container without systemd; a privileged systemd one
# Measured on a circlepool host (2 vCPU, 7.8 GB, 2026-12-08): 60 plain and 10 systemd containers ran side by side idle, a
# systemd one 50-140 MB. Running rows (14 plain containers, same day): 2.1 GB used, load 1.6. So 20 units on 8 GB;
# the 2 vCPUs are why not more.
PACK_UNITS = 20                      # units of a pack host of unknown size (E2E_PACK_UNITS overrides every size)
PACK_RESERVE_KB, UNIT_KB = 1_500_000, 320_000  # left to the host and docker; one unit with a row's activity
PACK_MAX = 24                        # whatever the memory: the pool's bigger hosts have 4 vCPUs
# several systemd (and watching) containers share the kernel's inotify limits: 128 instances ran out at ten
PACK_SYSCTL = 'sudo -n sysctl -qw fs.inotify.max_user_instances=8192 fs.inotify.max_user_watches=524288'


def packing():
    """'plain', 'systemd', or '' when this cell's Linux machines are whole hosts."""
    kind = os.environ.get('E2E_MACHINES') or ''
    return kind if kind in UNITS else ''


def pack_units(memory_kb=None):
    """The units a pack host holds: E2E_PACK_UNITS, else by its MemTotal."""
    if os.environ.get('E2E_PACK_UNITS'):
        return max(max(UNITS.values()), int(os.environ['E2E_PACK_UNITS']))
    if memory_kb is None:
        return PACK_UNITS
    return max(max(UNITS.values()), min(PACK_MAX, (memory_kb - PACK_RESERVE_KB) // UNIT_KB))


def browser_slots():
    return max(1, int(os.environ.get('E2E_BROWSER_SLOTS') or BROWSER_SLOTS))


def host_slots(memory_kb):
    """How many cells a browser host with this MemTotal serves. None, not known yet or unreadable, counts as small."""
    if memory_kb is not None and memory_kb >= FULL_SLOTS_MEMORY_KB:
        return browser_slots()
    return min(browser_slots(), SMALL_HOST_SLOTS)


def wants_browser(test):
    return any(need == 'browser' or need.startswith('account') for need in test.needs)


def slot_tool(*arguments):
    return pool.run_tool(*arguments, session=SLOT_SESSION)


def linux_need(test, platform):
    """The Linux hosts a cell of `test` on `platform` claims, from the row's declared needs: its devices (on macOS and
    Windows one of them is that machine, the others are Linux peers; containers each run on a Linux host of their own)
    and one browser runner for a row that has an account or a browser. selftests/test_hostbudget.py runs every row on
    every platform and compares this with what it claims."""
    devices = sum(int(need.partition(':')[2]) for need in test.needs if need.startswith('devices:'))
    if platform in (P.MACOS, P.WINDOWS):
        devices = max(devices - 1, 0)
    if platform != P.ALPINE and modal_host.wants(P.LINUX, test):  # alpine has no Modal image
        devices = 0  # every Linux machine, a Mac's or Windows host's peer included, is a Modal sandbox (fixtures/modal_host.py)
    return devices + int(wants_browser(test))


def placed_need(test):
    """The Linux hosts a row asks for by place (needs placed:N): claimed by name before the reservation and not part
    of it (devices.acquire, among)."""
    return sum(int(need.partition(':')[2]) for need in test.needs if need.startswith('placed:'))


def state_path():
    return Path(os.environ.get('E2E_HOST_BUDGET') or Path.home() / '.cache' / 'paperboat-e2e' / 'linux-budget.json')


@contextlib.contextmanager
def state():
    """{'waiting': {ticket: entry}, 'browsers': {host: {'purpose', 'lease_end', 'slots', 'users': {ticket: pid}}},
    'packs': {host: {'purpose', 'lease_end', 'slots' (units), 'users': {place: pid}, 'weights': {place: units}}}},
    under the lock every cell on this machine takes hosts under; what is left in it is saved."""
    path = state_path()
    path.parent.mkdir(parents=True, exist_ok=True)
    with open(f'{path}.lock', 'w') as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        try:
            saved = json.loads(path.read_text())
            found = {key: dict(saved.get(key) or {}) for key in ('waiting', 'browsers', 'packs')}
        except (OSError, ValueError, TypeError, AttributeError):
            found = {'waiting': {}, 'browsers': {}, 'packs': {}}
        try:
            yield found
        finally:
            temporary = path.with_name(f'{path.name}.{os.getpid()}.tmp')
            temporary.write_text(json.dumps(found))
            temporary.replace(path)


@contextlib.contextmanager
def queue():
    with state() as found:
        yield found['waiting']


def locked_by(name, purpose):
    try:
        return (pool.LOCKS / name / 'owner').read_text().strip() == purpose
    except OSError:
        return False


def settle(browsers, name, log=lambda text: None):
    """Drop `name`'s dead users; free its lock when none is left. -> what went wrong freeing it, or None."""
    entry = browsers[name]
    entry['users'] = {ticket: pid for ticket, pid in entry['users'].items() if alive(pid)}
    if not locked_by(name, entry['purpose']):
        del browsers[name]  # the lock expired or is another's by now: not ours to free
        return None
    if entry['users']:
        return None
    del browsers[name]
    done = slot_tool('free', name)
    if done.returncode:
        log(f'could not free the browser host {name}: {done.stderr[-300:]}')
        return done.stderr[-300:] or f'exit {done.returncode}'
    return None


class Slot:
    """One cell's place on a shared browser host; the claim interface (name, release) the harness uses for any host."""
    table, what = 'browsers', 'browser'

    def __init__(self, name, purpose, ticket, first, log=lambda text: None):
        self.name, self.purpose, self.ticket, self.first, self.log = name, purpose, ticket, first, log
        self.lost = False
        self._stop = threading.Event()
        self._thread = threading.Thread(target=self._renew, daemon=True)
        self._thread.start()

    def _renew(self):
        while not self._stop.wait(pool.RENEW_SECONDS):
            if not self.renew():
                return

    def renew(self):
        with state() as found:
            entry = found[self.table].get(self.name)
            if not entry or self.ticket not in entry['users'] or not locked_by(self.name, entry['purpose']):
                self.lost = True
                self.log(f'the {self.what} host lock on {self.name} is no longer ours: not renewing')
                return False
            done = slot_tool('renew', self.name, str(pool.hold_minutes(self.name)))
        if done.returncode:
            self.log(f'could not renew {self.name}: {done.stderr[-300:]}')
        return True

    def set_lease(self, end):
        """The epoch the host's lease ends (None: it has none), for the cells that ask to join."""
        with state() as found:
            if self.name in found[self.table]:
                found[self.table][self.name]['lease_end'] = end

    def set_memory(self, memory_kb):
        """The host's MemTotal in kB (None: unreadable), which decides how many cells may join it."""
        slots = host_slots(memory_kb)
        with state() as found:
            if self.name in found[self.table]:
                found[self.table][self.name]['slots'] = slots
        self.log(f'browser host {self.name}: MemTotal {memory_kb or "unknown"} kB, up to {slots} cell(s)')

    def release(self):
        self._stop.set()
        with state() as found:
            entry = found[self.table].get(self.name)
            if not entry or entry['users'].pop(self.ticket, None) is None:
                return
            entry.get('weights', {}).pop(self.ticket, None)
            problem = settle(found[self.table], self.name, self.log)
        if problem:
            raise AssertionError(f'runner free {self.name} failed: {problem}')


class Place(Slot):
    """One machine's place on a shared pack host."""
    table, what = 'packs', 'pack'

    def keep(self, why):
        """Its machine could not be cleared: nobody else joins the host, whose lock goes when this cell's process does
        (settle); whoever opens it again sweeps it first."""
        self._stop.set()
        with state() as found:
            if self.name in found[self.table]:
                found[self.table][self.name]['slots'] = 0
        self.log(f'NOT freeing {self.name}: {why}')

    def set_memory(self, memory_kb):
        units = pack_units(memory_kb)
        with state() as found:
            if self.name in found[self.table]:
                found[self.table][self.name]['slots'] = units
        self.log(f'pack host {self.name}: MemTotal {memory_kb or "unknown"} kB, {units} unit(s)')


def room(entry):
    return entry['slots'] - sum(entry.get('weights', {}).get(user, 1) for user in entry['users'])


def pack_plan(packs, machines, weight, need, rejected):
    """(joins, new): for each of `machines` the running pack host it goes on (the fullest with room whose lease covers
    `need`), and how many machines are left for hosts to be opened."""
    now = time.time()
    left = {name: room(entry) for name, entry in packs.items()
            if name not in rejected
            and (entry.get('lease_end') is None or entry['lease_end'] - now >= durations.capped_for(name, need))}
    joins = []
    while len(joins) < machines:
        fits = sorted(name for name, units in left.items() if units >= weight)
        if not fits:
            break
        name = min(fits, key=lambda item: left[item])
        left[name] -= weight
        joins.append(name)
    return joins, machines - len(joins)


def occupy(packs, name, place, weight, first, log):
    entry = packs[name]
    entry['users'][place] = os.getpid()
    entry['weights'][place] = weight
    return Place(name, entry['purpose'], place, first, log)


# what a cell that was killed left on a host: its containers and boxes, which nothing else removes
SWEEP = ('sudo -n docker ps -aq --filter name=az-box-c --filter name=pbe2e- | '
         'xargs -r sudo -n docker rm -f -v >/dev/null 2>&1; true')


def open_pack_host(packs, name, log):
    """Lock a new pack host. -> whether it is ours (False: another lane got it first)."""
    guard.require_golden(name, pool.ssh_alias(name))
    purpose = f'golden packed machines {secrets.token_hex(4)}'
    if not warm.adopt(name, purpose, session=SLOT_SESSION, log=log):
        done = slot_tool('take', name, str(pool.hold_minutes(name)), purpose)
        if done.returncode or done.stdout.split()[:1] != [name]:
            pool.refused(name, done, log)
            return False
    pool.golden_host(name).run(SWEEP, timeout=90)  # before anyone can join: the state is locked here
    packs[name] = {'purpose': purpose, 'lease_end': None, 'slots': pack_units(), 'users': {}, 'weights': {}}
    return True


def joinable(browsers, need, rejected):
    """The browser host to join: the fullest one with room whose lease covers `need`, so hosts empty out and free."""
    now = time.time()
    names = [name for name, entry in browsers.items()
             if name not in rejected
             and len(entry['users']) < min(browser_slots(), entry.get('slots') or host_slots(None))
             and (entry.get('lease_end') is None or entry['lease_end'] - now >= durations.capped_for(name, need))]
    return max(sorted(names), key=lambda name: len(browsers[name]['users']), default=None)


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
            owner = (pool.LOCKS / name / 'owner').read_text()
            held += owner.startswith('golden ') and not owner.startswith(warm.OWNER)  # warm hosts are in `free` already
        except OSError:
            pass
    return held


def release(claims, log=lambda text: None):
    for claim in claims:
        try:
            claim.release()
        except Exception as problem:  # the others must still be freed; this one expires
            log(f'could not free {claim.name}: {problem}')


def open_browser_host(browsers, name, ticket, log):
    """A Slot on a newly locked browser host, or None when another lane got it first."""
    guard.require_golden(name, pool.ssh_alias(name))
    purpose = f'golden browser slots {secrets.token_hex(4)}'
    from e2e.fixtures import warm
    if not warm.adopt(name, purpose, session=SLOT_SESSION, log=log):  # a warm host is taken over, with the slot session
        done = slot_tool('take', name, str(pool.hold_minutes(name)), purpose)
        if done.returncode or done.stdout.split()[:1] != [name]:
            pool.refused(name, done, log)
            return None
    users = {ticket: os.getpid()}
    browsers[name] = {'purpose': purpose, 'lease_end': None, 'slots': host_slots(None), 'users': users}
    return Slot(name, purpose, ticket, True, log)


def take_all(ticket, count, need, purpose, rejected, log=lambda text: None, browser=False, short=None, machines=0,
             weight=1):
    """The claims for `count` Linux hosts, or None with nothing held. With `browser` and shared browser hosts, one of
    the `count` is a Slot (first in the list): a free place on a running browser host, else a new host opened for it.
    When too few hosts are free, `short` (a list) gets how many are missing: the paid VMs reserve() may ask for.
    `machines`: that many Places of `weight` units on pack hosts besides, after the others in the list."""
    shared = browser and browser_slots() > 1
    with state() as found:
        waiting, browsers, packs, now = found['waiting'], found['browsers'], found['packs'], time.time()
        for name in list(packs):
            settle(packs, name, log)
        joins, unplaced = pack_plan(packs, machines, weight, need, rejected)
        opening = -(-unplaced // max(pack_units() // weight, 1)) if unplaced else 0
        for other, entry in list(waiting.items()):
            if not alive(entry['pid']) or now - entry['seen'] > STALE:
                del waiting[other]
        for name in list(browsers):
            settle(browsers, name, log)
        join = joinable(browsers, need, rejected) if shared else None
        own = count - 1 if join else count  # hosts that are this cell's alone, or its new browser host
        hosts = own + opening  # hosts to lock now
        mine = waiting.setdefault(ticket, {'pid': os.getpid(), 'since': now})
        mine.update(hosts=hosts, seen=now)
        free = pool.candidates(LINUX, need, rejected, log) if hosts else []
        usable = len(free) + held_by_golden_cells(pool.board()) if hosts else 0
        kept_for_others = sum(
            entry['hosts'] for other, entry in waiting.items()
            if (entry['since'], other) < (mine['since'], ticket) and now - entry['since'] >= PRIORITY_AFTER
            and entry['hosts'] <= usable)
        if hosts and len(free) - kept_for_others < hosts:
            if short is not None:
                short.append(hosts - max(len(free) - kept_for_others, 0))
            return None
        claims, places, opened, done = [], [], [], False
        try:
            for name in free:
                if len(claims) < own:
                    if shared and not join and not claims:
                        claim = open_browser_host(browsers, name, ticket, log)
                    else:
                        claim = pool.try_claim(name, purpose, log)
                    if claim:
                        claims.append(claim)
                elif len(opened) < opening:
                    # pool runners only: their size is known, and boxpool.sh starts boxes on nothing else
                    if guard.POOL_RUNNER.fullmatch(name) and open_pack_host(packs, name, log):
                        opened.append(name)
                else:
                    break
            if len(claims) < own or len(opened) < opening:
                return None  # another lane took some between the board and the take
            if join:
                browsers[join]['users'][ticket] = os.getpid()
                claims.insert(0, Slot(join, browsers[join]['purpose'], ticket, False, log))
            for number, name in enumerate(joins):
                places.append(occupy(packs, name, f'{ticket}#{number}', weight, False, log))
            for name in opened:
                first = True
                while len(places) < machines and room(packs[name]) >= weight:
                    places.append(occupy(packs, name, f'{ticket}#{len(places)}', weight, first, log))
                    first = False
            claims += places
            del waiting[ticket]
            done = True
            return claims
        finally:
            if not done:
                for claim in claims + [place for place in places if place not in claims]:
                    if isinstance(claim, Slot):  # the state is already locked here
                        claim._stop.set()
                        table = packs if isinstance(claim, Place) else browsers
                        if claim.name in table:
                            table[claim.name]['users'].pop(claim.ticket, None)
                            table[claim.name].get('weights', {}).pop(claim.ticket, None)
                            settle(table, claim.name, log)
                    else:
                        release([claim], log)
                for name in opened:  # locked for this cell and now empty
                    if name in packs:
                        settle(packs, name, log)


def leave(ticket):
    with queue() as waiting:
        waiting.pop(ticket, None)


def paid_hosts(t, wanted, need, purpose, prepare, held):
    """Up to `wanted` Blacksmith Linux VMs for a reservation, each prepared as any reserved host is, appended to `held`
    one by one so that the caller frees whatever was taken. -> whether all `wanted` were had. A VM is a fresh machine
    of the pool's own workflow (linuxpool.yml: Go, gcc, postgres, docker), so it is accepted on the same checks."""
    for _ in range(wanted):
        asking = blacksmith.OnDemand(t, P.LINUX, need, f'{purpose} paid{len(t.blacksmith) + 1}')  # one lock owner each
        vm = asking.take()
        if vm is None:
            return False
        vm.deferred = True
        held.append(vm)
        try:
            prepare(vm)
        except V.SetupError as problem:
            t.log(f'rejected the Blacksmith VM {vm.name}: {problem}'[:700])
            return False
    return True


def reserve(t, count, need, purpose, prepare, browser=False, machines=0, weight=1):
    """`count` Linux claims, each accepted by prepare(claim) (SetupError rejects its host; `browser`: see take_all).
    All or nothing: while any is missing or rejected, the cell holds none and waits in the queue, out of its queue
    budget (t.runner_wait), which counts against neither its setup nor its test time. SetupError when that budget is
    used up. Hosts that no pool host can be are paid Blacksmith VMs when the run's E2E_BLACKSMITH_MAX allows (one per
    missing host, after every free pool host was counted); they belong to the reservation, are never shared as a
    browser host, and are destroyed by whatever frees the claim. A VM that cannot be had or is rejected frees the
    ones taken for it, and no paid VM is asked for again for PAID_RETRY. `machines`: Places besides (take_all); a
    cell that packs asks for no paid VM. Before any paid VM, a shortfall is made up by starting exactly that many
    free runners on demand (pool.start_runners: circlepool, then linuxpool); the ones nobody ended up holding are ended
    when the reservation is over, and a held one ends when its holder releases it (pool.Claim.release)."""
    ticket = f'{os.getpid()}-{t.tag}'
    rejected, since, last, said = {}, {}, 'not enough free hosts', False
    held, paid_again, start_again, started, done = [], 0.0, 0.0, [], False
    try:
        while True:
            for name in [name for name, when in since.items() if time.monotonic() - when > FORGET_REJECTED]:
                del since[name], rejected[name]
            short = []
            remaining = count - len(held)
            claims = (take_all(ticket, remaining, need, purpose, rejected, t.log, browser, short,
                               machines, weight) if remaining or machines else [])
            if claims is None and short and time.monotonic() >= start_again and not pool.reboot_only(LINUX):
                try:  # free runners first, exactly the missing ones: the next take finds them on the board
                    with t.runner_wait.spending():
                        started += pool.start_runners(LINUX, short[0], need, t.log)
                    if t.runner_wait.queue_left > 0:
                        continue
                except V.SetupError as problem:
                    last = f'free runners could not be started: {problem}'[:600]
                    start_again = time.monotonic() + pool.START_RETRY
                    t.log(last)
            if (claims is None and short and not machines and time.monotonic() >= paid_again and blacksmith.linux_allowed()
                    and not pool.reboot_only(LINUX)):  # a paid VM does not come back from a reboot
                if paid_hosts(t, short[0], need, purpose, prepare, held):
                    continue  # the pool hosts that remain are taken now
                detail = (t.blacksmith[-1]['detail'] if t.blacksmith else '') or 'the run holds its cap or it is off'
                last = f'a Blacksmith VM could not be had or was rejected (see the log): {detail}'[:600]
                release(held, t.log)
                held.clear()
                paid_again = time.monotonic() + PAID_RETRY
            elif claims is not None:
                accepted = False
                try:
                    for claim in claims:
                        try:
                            prepare(claim)
                        except V.SetupError as problem:
                            last = rejected[claim.name] = f'{claim.name}: {problem}'[:600]
                            since[claim.name] = time.monotonic()
                            t.log(f'rejected runner {last}; freeing all {count + machines} reserved Linux places')
                            break
                    else:
                        accepted = True
                finally:
                    if not accepted:
                        release(claims, t.log)
                if accepted:
                    done = True
                    t.log(f'reserved {count} Linux host(s) and {machines} packed place(s): '
                          f'{", ".join(claim.name for claim in claims + held)}'
                          + (f' ({len(held)} paid Blacksmith VM(s))' if held else ''))
                    return claims + held
            if t.runner_wait.queue_left <= 0:
                raise V.SetupError(f'could not get {count} Linux host(s) at once within the queue budget of '
                                   f'{t.runner_wait.queue_budget}s (need {need}s of lease); holding none; last: {last}')
            if not said:
                said = True
                t.log(f'queued for {count} Linux host(s) at once, holding {len(held)}')
            t.runner_wait.queued(POLL)
    finally:
        if not done:
            release(held, t.log)
        pool.end_unclaimed(started, t.log)  # runners started for this reservation that nobody holds (a held one ends with its holder)
        leave(ticket)
