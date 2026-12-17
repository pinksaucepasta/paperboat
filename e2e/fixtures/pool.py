"""Claiming pool runners through ~/bin/runner, the one lock every lane shares.

`runner take <name>` is atomic, so parallel cell processes never get the same machine. A claim is renewed from a
background thread while the cell lives and expires by itself if the process dies. Only a lock that still carries this
claim's own purpose is renewed or freed: another holder's lock is never touched.

Besides the pool runners, our own machines can serve as golden devices: the `static` pool, one machine per line of
STATIC_HOSTS, `name ssh-alias linux|macos|windows` (spaces or tabs, # comments). `name` is what `runner take` locks
and `runner board` lists; a linux one serves what linuxpool serves, and so on. They are tried before pool runners and
have no lease end. A machine the runner tool does not list cannot be locked, so it is never used. Without the file
nothing changes. When no free host will do for a macOS or Windows claim, fixtures/blacksmith.py can start a paid VM.

Only pool runners and az-* machines are ever claimed (platforms/guard.py): any other entry in the list, or an az-
entry that leads to a lane host, is refused by name and never locked.

A fourth field `reboot` marks a static host that comes back after a reboot (an Azure VM; a pool runner's job ends when
it reboots). A cell whose row reboots its hosts (plan.Row.reboot, E2E_REBOOT_HOSTS=1) is offered only those of the pool
it claims from, nothing else (no pool runner, warm host or paid VM); every other cell leaves them alone. A pool with
no reboot host (macOS today) is claimed as usual, and the row's reboot step reports what happened.
"""
import os
from pathlib import Path
import random
import re
import shlex
import subprocess
import threading
import time
from typing import NamedTuple

from e2e.core import config, platforms as P, verdict as V
from e2e.fixtures import durations, modal_host
from e2e.platforms import guard
from e2e.platforms.ssh import SshHost

TOOL = Path(os.environ.get('E2E_RUNNER_TOOL') or Path.home() / 'bin' / 'runner')
LOCKS = Path(os.environ.get('E2E_RUNNER_LOCKS') or Path.home() / 'paperboat-private' / 'locks-1122')
SSH_DIR = Path(os.environ.get('E2E_SSH_DIR') or Path.home() / '.ssh')
POOLS = {P.LINUX: P.LINUX_POOL, P.DEBIAN: P.LINUX_POOL, P.UBUNTU: P.LINUX_POOL, P.ALPINE: P.LINUX_POOL,
         P.MACOS: 'macpool', P.WINDOWS: 'winpool'}
STATIC_HOSTS = Path(os.environ.get('E2E_STATIC_HOSTS')
                    or Path.home() / '.config' / 'paperboat-dev' / 'static-hosts.tsv')
STATIC_PLATFORMS = {P.LINUX_POOL: P.LINUX, 'macpool': P.MACOS, 'winpool': P.WINDOWS}
STATIC_NAME = re.compile(r'(?!(?:linux|circle|mac|win)pool\b)[A-Za-z0-9][A-Za-z0-9._-]{0,62}')
STATIC_ALIAS = re.compile(r'(?:[A-Za-z0-9_][A-Za-z0-9._-]{0,62}@)?[A-Za-z0-9][A-Za-z0-9._-]{0,252}')
BOX_PREFIX = 'az-box-'  # a box: a privileged systemd container on a claimed pool host (tools/device-smoke/boxpool.sh)
CELL_BOX_PREFIX = BOX_PREFIX + 'c'  # one cell's own box (fixtures/packed.py): listed so it can be reached, offered to nobody
HOLD_MINUTES = 20   # a dead cell's runner is free again after this long
RENEW_SECONDS = 240
TAKE_MARGIN_MINUTES = 20  # `runner take` refuses a pool host with less lease left than the hold plus this


def run_tool(*arguments, timeout=150, session=None):
    """`session`: the runner tool's lock owner for this call (it reads T3CODE_THREAD_ID first); None is the caller's."""
    return subprocess.run([str(TOOL), *arguments], capture_output=True, text=True, timeout=timeout, check=False,
                          stdin=subprocess.DEVNULL,
                          env=dict(os.environ, T3CODE_THREAD_ID=session) if session else None)


def parse_board(text, pool):
    """[(name, up, free)] for the machines of one pool; a Linux pool serves every Linux pool's machines (P.LINUX_POOLS)."""
    machines = []
    pools = P.LINUX_POOLS if pool in P.LINUX_POOLS else (pool,)
    for line in text.splitlines():
        parts = line.split()
        if len(parts) >= 3 and any(parts[0] == name or parts[0].startswith(name + '-') for name in pools):
            machines.append((parts[0], parts[1] == 'up', parts[2] == 'FREE'))
    return machines


class StaticHost(NamedTuple):
    name: str
    alias: str
    platform: str


REBOOT_TAG = 'reboot'


def read_static():
    """({name: StaticHost}, {names tagged reboot}) from STATIC_HOSTS; ({}, set()) without the file. A line that cannot
    be read is a SetupError, so a typo never silently drops a machine; the error names the line number, not what the
    file says."""
    try:
        text = STATIC_HOSTS.read_text(encoding='utf-8')
    except FileNotFoundError:
        return {}, set()
    except (OSError, UnicodeDecodeError) as problem:
        raise V.SetupError(f'cannot read the static host list: {type(problem).__name__}') from None
    hosts, reboot = {}, set()
    for number, line in enumerate(text.splitlines(), 1):
        fields = line.split()
        if not fields or fields[0].startswith('#'):
            continue
        if (len(fields) not in (3, 4) or not STATIC_NAME.fullmatch(fields[0]) or not STATIC_ALIAS.fullmatch(fields[1])
                or fields[2] not in STATIC_PLATFORMS.values() or fields[0] in hosts
                or (len(fields) == 4 and fields[3] != REBOOT_TAG)):
            raise V.SetupError(f'static host list line {number}: want `name ssh-alias linux|macos|windows [reboot]` '
                               'with a name used once that is not a pool runner\'s')
        hosts[fields[0]] = StaticHost(*fields[:3])
        if len(fields) == 4:
            reboot.add(fields[0])
    return hosts, reboot


def static_hosts():
    """{name: StaticHost} from STATIC_HOSTS (read_static)."""
    return read_static()[0]


def reboot_tagged():
    """The names of static_hosts() tagged `reboot`."""
    hosts = static_hosts()
    return {name for name in read_static()[1] if name in hosts}


def reboot_hosts(pool=None):
    """The static hosts tagged `reboot` (of `pool`'s platform when given), in file order."""
    tagged = reboot_tagged()
    return [name for name, host in static_hosts().items() if name in tagged
            and (pool is None or host.platform == STATIC_PLATFORMS.get(pool))]


def reboot_cell():
    """True in a cell whose row reboots its hosts (plan.Row.reboot)."""
    return os.environ.get('E2E_REBOOT_HOSTS') == '1'


def reboot_only(pool):
    """The reboot hosts this cell must claim from `pool`, or None when it may claim as usual."""
    if not reboot_cell():
        return None
    return reboot_hosts(pool) or None


def ssh_alias(name):
    """The ssh alias of a claimed machine: a pool runner's is its name."""
    host = static_hosts().get(name)
    return host.alias if host else name


def golden_host(name):
    """The SshHost of a claimed machine, only for a golden one."""
    alias = ssh_alias(name)
    guard.require_golden(name, alias)
    return SshHost(alias, options=guard.modal_ssh_options(name), claimed_as=name)


def offered(names, rejected, log=lambda text: None):
    """The golden ones of `names`; each other is refused once, into `rejected` and the log."""
    golden = []
    for name in names:
        if name in rejected:
            continue
        try:
            guard.require_golden(name, ssh_alias(name))
            golden.append(name)
        except V.SetupError as problem:
            rejected[name] = f'{name}: {problem}'[:600]
            log(f'not usable: {rejected[name]}')
    return golden


def lease_left(name, now=None):
    """Seconds until the GitHub job behind this runner ends, from the dispatch note (<epoch> <hours>) the pool script
    wrote; None when there is no note or it is older than a runner that is evidently still up."""
    pool, _, slot = name.rpartition('-')
    try:
        at, hours = (SSH_DIR / f'{pool}-claims' / f'{slot}.lease').read_text().split()[:2]
        left = int(at) + int(hours) * 3600 - (time.time() if now is None else now)
    except (OSError, ValueError):
        return None
    return left if left > 0 else None


# The pool workflows keep a runner alive in one step whose environment carries HOURS and whose deadline counts from
# the step's start, so the runner itself says when its lease ends. Only the HOURS field is ever printed.
LINUX_LEASE_PROBE = r"""best=-1; hours=
for pid in $(pgrep -u runner); do
  h=$(cat /proc/$pid/environ 2>/dev/null | tr '\0' '\n' | sed -n 's/^HOURS=\([1-5]\)$/\1/p' | head -n 1)
  [ -n "$h" ] || continue
  age=$(ps -o etimes= -p $pid | tr -d ' ')
  if [ "${age:-0}" -gt "$best" ]; then best=$age; hours=$h; fi
done
[ -n "$hours" ] && echo "lease-left $((hours * 3600 - best))" """
LEASE_PROBES = {
    'linuxpool': LINUX_LEASE_PROBE, 'circlepool': LINUX_LEASE_PROBE,  # circlepool-host.sh holds the lease the same way
    'macpool': r"""ps -axwwE -o etime=,command= 2>/dev/null | awk '
match($0, / HOURS=[1-5]( |$)/) { h = substr($0, RSTART + 7, 1); n = split($1, part, /[-:]/); s = 0
  if (index($1, "-")) { s = part[1] * 86400; i = 2 } else i = 1
  m = 0; for (; i <= n; i++) m = m * 60 + part[i]; s += m
  if (s > best) { best = s; hours = h } }
END { if (hours) printf "lease-left %d\n", hours * 3600 - best }' """,
}


def runner_lease_left(host, pool_name):
    """Seconds of lease left as the runner itself shows it; None when it cannot say (windows: no probe)."""
    script = LEASE_PROBES.get(pool_name)
    if not script:
        return None
    found = re.search(r'lease-left (-?\d+)', host.run('bash -c ' + shlex.quote(script), timeout=90).stdout)
    return int(found.group(1)) if found else None


def require_lease(host, name, need, log=lambda text: None):
    """SetupError unless the runner's GitHub job provably covers `need` seconds. The runner's own answer wins over
    the dispatch note; a runner whose lease cannot be established at all is not used. A static host is our own
    machine: no job ends it (None)."""
    if name in static_hosts() or modal_host.is_modal(name):
        log(f'{name} is a static host or a Modal sandbox (its own timeout covers the cell): no lease end, needed {need}s')
        return None
    pool_name = name.rpartition('-')[0]
    if pool_name == 'circlepool' and need >= durations.CIRCLE_HOST_SECONDS:
        # Capped, it was accepted and died under the cell: G-40's 1801 s exec (4800 s) lost its target mid-exec (golden 2026-12-17).
        raise V.SetupError(f'no circlepool host lives the {need}s the cell needs: a linuxpool or static host serves it')
    need = durations.capped_for(name, need)
    noted, probed = lease_left(name), runner_lease_left(host, pool_name)
    left = probed if probed is not None else noted
    log(f'lease of {name}: on the runner {"unknown" if probed is None else int(probed)}s, '
        f'dispatch note {"unknown" if noted is None else int(noted)}s, needed {need}s')
    if left is None:
        raise V.SetupError('its lease end is unknown')
    if left < need:
        raise V.SetupError(f'its lease ends in {int(left)}s, the cell needs {need}s')
    return int(left)


PROBE_AGAIN = 10  # a runner that did not answer is asked once more after this
START_RETRY = 300  # after a start of free runners failed, none is asked for again this long (the paid fallback may run)


def board_down(name, text):
    """The board's own words when it shows `name` down (a DEAD one is down too), else None."""
    for line in text.splitlines():
        parts = line.split()
        if len(parts) >= 2 and parts[0] == name and parts[1] == 'down':
            return 'DEAD' if parts[2:3] == ['DEAD'] else 'down'
    return None


class RunnerWatch:
    """Whether one claimed runner is gone, for the verdict of a failed cell. Proof is both: it does not answer over
    ssh, and the board shows it down or DEAD or its lease is past. A runner that answered when the cell failed was
    alive then, whatever happens to it later."""

    def __init__(self, name, lease_end, answers, log=lambda text: None):
        self.name, self.lease_end, self.answers, self.log = name, lease_end, answers, log
        self.alive = False

    def _answers(self):
        try:
            return bool(self.answers())
        except Exception as problem:  # a refused login of a machine shutting down, a hung ssh
            self.log(f'runner {self.name} could not be asked: {type(problem).__name__}: {problem}')
            return False

    def gone(self, failed_at):
        """Why the runner is gone, or None without proof. May be asked again: the board can lag behind a death."""
        if self.alive:
            return None
        if self._answers():
            self.alive = True
            return None
        time.sleep(PROBE_AGAIN)
        if self._answers():
            self.alive = True
            return None
        proof = []
        if self.lease_end is not None and failed_at >= self.lease_end:
            proof.append(f'its lease ended {int(failed_at - self.lease_end)}s before the cell failed')
        try:
            state = board_down(self.name, board())
        except Exception as problem:
            self.log(f'no board to ask about {self.name}: {type(problem).__name__}: {problem}')
            state = None
        if state:
            proof.append(f'the runner board shows it {state}')
        if not proof:
            self.log(f'runner {self.name} does not answer, but nothing proves it gone')
            return None
        return f'{self.name} does not answer over ssh and ' + ' and '.join(proof)


def order(names, need, now=None):
    """Candidates in the order to try them: those whose dispatch note covers `need` first (shuffled, so parallel cells
    spread out), then those with no usable note (require_lease decides from the runner itself); one whose note says it
    ends too soon is not offered."""
    known, unknown = [], []
    for name in names:
        left = lease_left(name, now)
        if left is None:
            unknown.append(name)
        elif left >= durations.capped_for(name, need):
            known.append(name)
    random.shuffle(known)
    random.shuffle(unknown)
    return known + unknown


def hold_minutes(name):
    """The hold to take and renew `name` for. A circlepool host lives 60 minutes: with the full hold `runner take` refused
    it after its first 20, so its hold is what leaves the lease durations.capped_for asks of it."""
    asked = durations.capped_for(name, (HOLD_MINUTES + TAKE_MARGIN_MINUTES) * 60) // 60
    return max(5, asked - TAKE_MARGIN_MINUTES)


def refused(name, done, log, told=set()):
    """Say once why `runner take` would not give `name`: unsaid, cells queued an hour beside an idle host."""
    if name not in told:
        told.add(name)
        log(f'runner take {name} refused: {" ".join(done.stderr.split())[:300]}')


class Claim:
    def __init__(self, name, purpose, log=lambda text: None):
        self.name, self.purpose, self.log = name, purpose, log
        self._stop = threading.Event()
        self.lost = False
        self._thread = threading.Thread(target=self._renew, daemon=True)
        self._thread.start()

    def runner(self, *arguments):
        return run_tool(*arguments)

    def mine(self):
        try:
            return (LOCKS / self.name / 'owner').read_text().strip() == self.purpose
        except OSError:
            return False

    def _renew(self):
        while not self._stop.wait(RENEW_SECONDS):
            if not self.mine():
                self.lost = True
                self.log(f'runner lock on {self.name} is no longer ours: not renewing')
                return
            done = self.runner('renew', self.name, str(hold_minutes(self.name)))
            if done.returncode:
                self.log(f'could not renew {self.name}: {done.stderr[-300:]}')

    def keep(self, why):
        """Do not hand the machine back: stop renewing and leave the lock to expire by itself."""
        self._stop.set()
        self.log(f'NOT freeing {self.name}: {why}')

    def release(self):
        self._stop.set()
        if not self.mine():
            self.log(f'not freeing {self.name}: its lock is not ours any more')
            return
        end_runner(self.name, self.log)  # an on-demand runner first: freed first, another cell could take it as it ends
        done = run_tool('free', self.name)
        if done.returncode:
            raise AssertionError(f'runner free {self.name} failed: {done.stderr[-300:]}')
        if self.name.startswith(BOX_PREFIX):  # the last box of a host to be freed hands the host back
            reaped = subprocess.run(['bash', str(config.DEVICE_SMOKE / 'boxpool.sh'), 'reap'], capture_output=True, text=True,
                                    timeout=300, check=False, stdin=subprocess.DEVNULL)
            self.log(f'boxpool reap: exit {reaped.returncode} {(reaped.stdout + reaped.stderr)[-200:].strip()}')


def free_quietly(claim, log):
    """release() that never raises, for where a raise would replace a result or hide the error that matters. A lock
    that would not go expires by itself."""
    try:
        claim.release()
    except Exception as problem:
        log(f'COULD NOT FREE the runner lock on {claim.name} (it expires by itself): '
            f'{type(problem).__name__}: {problem}')


def try_claim(name, purpose, log=lambda text: None):
    """The Claim, or None when another lane got there first (or the machine went down). A machine that is not golden
    is never locked (SetupError)."""
    guard.require_golden(name, ssh_alias(name))
    from e2e.fixtures import warm
    if warm.adopt(name, purpose, log=log):
        return Claim(name, purpose, log)
    done = run_tool('take', name, str(hold_minutes(name)), purpose)
    if done.returncode == 0 and done.stdout.split() and done.stdout.split()[0] == name:
        return Claim(name, purpose, log)
    refused(name, done, log)
    return None


def board():
    done = run_tool('board')
    if done.returncode:
        raise V.SetupError(f'runner board failed: {done.stderr[-500:]}')
    return done.stdout


def free_machines(pool, text=None):
    return [name for name, up, free in parse_board(board() if text is None else text, pool) if up and free]


# Runners on demand. No keeper and no warm pool (a kept-up pool got an account banned): a claim that finds too few free
# hosts starts exactly the missing ones with the pool's own `<pool>.sh start`, and the runner ends when its claim is
# released (Claim.release) or, if nobody took it, when the claim that asked for it is over (end_unclaimed). Free
# runners only: Blacksmith (fixtures/blacksmith.py) stays the last resort.
POOL_DIR = Path(os.environ.get('RUNNER_POOL_DIR')  # where ~/bin/runner finds linuxpool.sh, macpool.sh and winpool.sh
                or Path.home() / 'pb-wt-pools-keep' / 'tools' / 'device-smoke')
POOL_OWNER = os.environ.get('E2E_POOL_OWNER') or str(Path.home() / 'paperboat')  # what `runner take` records as owner
LEDGER = Path(os.environ.get('E2E_ON_DEMAND_DIR') or Path.home() / '.cache' / 'paperboat-e2e' / 'on-demand')
START_TIMEOUT = 1500    # one start: dispatch, then the runners' own 15 minute wait for ssh
START_TRIES = 3
START_BACKOFF = 30      # seconds before the second try, doubled for each next
END_TIMEOUT = 180
MAX_HOURS = {'circlepool': 1}   # CircleCI's free plan ends a job after 60 minutes; GitHub's pool scripts take 1-5
STARTED = re.compile(r'^started machines ([0-9 ]+) for', re.M)
ONLY_FREE = re.compile(r'only ([0-9]+) of')
PLAN_ROW = re.compile(r'^\d+-\d+\s+(\S+)\s+(?:#\d+\s+)?\d+-\d+\s+ready, (\d+) of', re.M)  # linuxpool.sh plan


def pool_script(pool_name):
    """circlepool.sh is in this checkout; the other pool scripts are where the runner tool keeps them. E2E_POOL_SCRIPTS
    (a directory) replaces both: the selftests point it at a fake, so none can start a real runner."""
    if os.environ.get('E2E_POOL_SCRIPTS'):
        return Path(os.environ['E2E_POOL_SCRIPTS']) / f'{pool_name}.sh'
    here = config.DEVICE_SMOKE / f'{pool_name}.sh'
    return here if here.exists() else POOL_DIR / f'{pool_name}.sh'


def run_script(pool_name, *arguments, timeout, account=None, end=False):
    """CompletedProcess of `<pool>.sh ARGS`; its stderr is kept when it timed out. `account`: linuxpool's runner
    repository (POOL_GH); `end`: POOL_END=1, which makes `stop` really end the runner."""
    # as the 12-08 full run started its runners by hand (e2e-night-2026-12-08/pools/env.sh): no machine-record revoke, no scan
    env = dict({'POOL_REVOKE': '0', 'POOL_ONDEMAND_SCAN': '0'}, **os.environ, **{f'{pool_name.upper()}_OWNER': POOL_OWNER})
    env.pop('POOL_GH', None)
    if account:
        env['POOL_GH'] = account
    if end:
        env['POOL_END'] = '1'
    try:
        return subprocess.run(['bash', str(pool_script(pool_name)), *arguments], capture_output=True, text=True,
                              timeout=timeout, check=False, stdin=subprocess.DEVNULL, env=env, cwd=config.REPO)
    except subprocess.TimeoutExpired as problem:
        text = problem.stderr.decode(errors='replace') if isinstance(problem.stderr, bytes) else (problem.stderr or '')
        return subprocess.CompletedProcess(problem.cmd, None, '', text + f'\ntimed out after {timeout}s')


def tail(done):
    return ' '.join((done.stderr or '').split())[-300:]


def lease_hours(pool_name, need):
    """Hours a started runner lives: its claim's lease (`need`, capped as the pool caps it) plus the margin `runner take` wants."""
    wanted = -(-(durations.capped_for(f'{pool_name}-0', need) + (TAKE_MARGIN_MINUTES + 5) * 60) // 3600)
    return max(1, min(wanted, MAX_HOURS.get(pool_name, 5)))


def note_started(pool_name, text):
    """Write the runners a start announced into the ledger, so that whatever happens next can still end them."""
    names = [f'{pool_name}-{slot}' for found in STARTED.findall(text) for slot in found.split()]
    LEDGER.mkdir(parents=True, exist_ok=True)
    for name in names:
        (LEDGER / name).write_text(f'{os.getpid()}\n')
    return names


def end_runner(name, log=lambda text: None):
    """End the job behind a runner this harness started on demand (not any other); never raises. True when it ended."""
    mark = LEDGER / name
    if not mark.exists():
        return False
    pool_name, _, slot = name.rpartition('-')
    try:
        done = run_script(pool_name, 'stop', slot, timeout=END_TIMEOUT, end=True)
    except Exception as problem:  # the script is missing, or it hung
        done = subprocess.CompletedProcess([], 1, '', f'{type(problem).__name__}: {problem}')
    mark.unlink(missing_ok=True)
    if done.returncode == 0:
        log(f'ended the on-demand runner {name}')
        return True
    log(f'COULD NOT END the on-demand runner {name} (it ends by itself with its lease): exit {done.returncode}: {tail(done)}')
    return False


def end_unclaimed(names, log=lambda text: None):
    """End those of `names` nobody holds: the claim that asked for them is over. A held one is its holder's to end."""
    if not names:
        return
    try:
        text = board()
    except V.SetupError as problem:
        log(f'cannot tell which on-demand runners are unclaimed, leaving them to their lease: {problem}')
        return
    for name in names:
        listed = {found[0]: found for found in parse_board(text, name.rpartition('-')[0])}
        if name in listed and listed[name][2]:
            end_runner(name, log)


def start_one(pool_name, count, hours, log):
    """The names of up to `count` runners started in `pool_name`'s own way, one account at a time for linuxpool, which
    spreads over the accounts `linuxpool.sh plan` lists as ready. SetupError, naming the step, when it started none."""
    if pool_name == 'linuxpool':
        plan = run_script(pool_name, 'plan', str(min(count, 80)), timeout=60)
        accounts = [(None if key == 'linuxpool-gh' else key, int(cap)) for key, cap in PLAN_ROW.findall(plan.stdout)]
        if not accounts:
            raise V.SetupError(f'step "linuxpool.sh plan {count}": no runner account is ready ({tail(plan) or plan.stdout[-200:]})')
    else:
        accounts = [(None, count)]
    names, problems = [], []
    for account, cap in accounts:
        want = min(count - len(names), cap)
        for attempt in range(START_TRIES):
            if want <= 0:
                break
            if attempt:
                time.sleep(START_BACKOFF * 2 ** (attempt - 1))
            log(f'starting {want} free {pool_name} runner(s)' + (f' on account {account}' if account else '') + f' for {hours}h')
            done = run_script(pool_name, 'start', str(want), str(hours), timeout=START_TIMEOUT, account=account)
            dispatched = note_started(pool_name, done.stderr or '')
            if done.returncode == 0:
                names += dispatched
                break
            for name in dispatched:  # asked for but not answering: do not leave it
                end_runner(name, log)
            problems.append(f'step "{pool_name}.sh start {want} {hours}": exit {done.returncode}: {tail(done)}')
            log(problems[-1])
            if done.returncode in (2, 127):  # wrong usage or missing configuration, or no script: trying again changes nothing
                break
            only = ONLY_FREE.search(done.stderr or '')
            if only:  # the pool has fewer free slots than asked: ask for what it has, once
                want = min(want, int(only.group(1)))
                if not want:
                    break
    if not names:
        raise V.SetupError('; '.join(problems[-2:]) or f'{pool_name}.sh start announced no runner')
    return names


def start_runners(pool_name, count, need, log=lambda text: None):
    """Start exactly `count` free runners for a claim of `pool_name` (a Linux pool: circlepool first, then linuxpool for
    what it could not give) and return the names of those that came up and answer ssh: fewer than `count` when a pool ran
    out (the caller's next round asks for what is still missing). SetupError, naming the failed step(s), when none did."""
    pools = P.LINUX_POOLS if pool_name in P.LINUX_POOLS else (pool_name,)
    names, problems = [], []
    for each in pools:
        if len(names) >= count:
            break
        if each == 'circlepool' and need >= durations.CIRCLE_HOST_SECONDS:  # require_lease refuses its hosts
            problems.append(f'no circlepool host lives the {need}s the claim needs')
            continue
        try:
            names += start_one(each, count - len(names), lease_hours(each, need), log)
        except V.SetupError as problem:
            problems.append(str(problem))
    if not names:
        raise V.SetupError(f'could not start {count} free {pool_name} runner(s): ' + '; '.join(problems))
    if len(names) < count:
        log(f'started {len(names)} of {count} free {pool_name} runner(s): ' + '; '.join(problems))
    return names


UNLISTED = 'the runner tool does not list this static host, so it cannot be locked'


def static_candidates(pool, text, rejected, log=lambda text: None):
    """(free, unlisted): the golden static hosts serving `pool` that the board shows up and FREE, and those it does
    not list at all (the runner tool cannot lock them). A reboot cell gets only its reboot hosts; any other cell none."""
    real = os.environ.get('E2E_REAL_HOSTS') == '1'  # a cell with a row that needs a real machine (plan.ROWS `real`)
    hosts, reboot = static_hosts(), reboot_tagged()
    only = reboot_only(pool)
    names = offered([host.name for host in hosts.values() if host.platform == STATIC_PLATFORMS.get(pool)
                     and not host.name.startswith(CELL_BOX_PREFIX)
                     and not (real and host.name.startswith(BOX_PREFIX))
                     and ((host.name in only) if only else host.name not in reboot)], rejected, log)
    lines = {parts[0]: parts[1:3] for parts in (line.split() for line in text.splitlines()) if len(parts) >= 3}
    return ([name for name in names if lines.get(name) == ['up', 'FREE']],
            [name for name in names if name not in lines])


def candidates(pool, need, rejected, log=lambda text: None):
    """Machines to try now: the run's warm hosts first (fixtures/warm.py: already claimed for it), then the rest."""
    from e2e.fixtures import warm
    if reboot_only(pool):  # its reboot hosts only: no warm host, no pool runner
        return free_candidates(pool, need, rejected, log)
    kept = offered(warm.available(pool, rejected), rejected, log)
    return kept + [name for name in free_candidates(pool, need, rejected, log) if name not in kept]


def free_candidates(pool, need, rejected, log=lambda text: None):
    """Machines to try now, in order: free static hosts first (they leave the pool runners to others and never end),
    then free pool runners. Only golden ones."""
    if not static_hosts():
        return order(offered(free_machines(pool), rejected, log), need)
    text = board()
    own, unlisted = static_candidates(pool, text, rejected, log)
    for name in unlisted:
        rejected[name] = f'{name}: {UNLISTED}'
        log(f'not usable: {rejected[name]}')
    random.shuffle(own)
    if reboot_only(pool):
        return [name for name in own if name not in rejected]
    return ([name for name in own if name not in rejected]
            + order(offered(free_machines(pool, text), rejected, log), need))


def claim_prepared(pool, need, purpose, prepare, wait=1500, log=lambda text: None, patience=None, on_demand=None,
                   among=None):
    """(claim, value): a free runner of `pool` whose lease covers `need` seconds and which prepare(name) accepts.
    prepare raises SetupError to reject a machine. Waits up to `wait` seconds for one to become free, or, with
    `patience` (the cell's context.RunnerWait), as long as the budget all its claims share still lasts.

    `among` limits the claim to these machine names (a row whose host must be in a given place).

    `on_demand` (fixtures/blacksmith.OnDemand) is asked for a paid VM only after every free machine was tried and
    none was usable; that VM passes the same prepare, and is destroyed when prepare does not accept it."""
    deadline, rejected, last = time.monotonic() + wait, {}, 'no free machine on the board'

    def prepared(claim):
        nonlocal last
        try:
            return True, prepare(claim.name)
        except V.SetupError as problem:
            last = rejected[claim.name] = f'{claim.name}: {problem}'[:600]
            log(f'rejected runner {last}')
            free_quietly(claim, log)
            return False, None
        except BaseException:
            free_quietly(claim, log)
            raise

    started, start_again, free_why = [], 0.0, ''
    try:
        while True:
            for name in candidates(pool, need, rejected, log):
                if among is not None and name not in among:
                    continue
                claim = try_claim(name, purpose, log)
                if not claim:
                    continue
                accepted, value = prepared(claim)
                if accepted:
                    return claim, value
            asked = False
            if time.monotonic() >= start_again and not reboot_only(pool) and among is None:  # free runners, started on demand
                try:  # the one this claim needs; the next pass finds it on the board
                    started += start_runners(pool, 1, need, log)
                    asked = True
                except V.SetupError as problem:
                    free_why = str(problem)[:600]
                    start_again = time.monotonic() + START_RETRY
                    log(f'no free runner could be started: {free_why}')
            claim = on_demand.take() if on_demand and not asked and not reboot_only(pool) else None  # a paid VM does not survive a reboot
            if claim:
                accepted, value = prepared(claim)
                if accepted:
                    return claim, value
            if patience.left <= 0 if patience else time.monotonic() >= deadline:
                spent = 'the cell\'s shared wait for runners is used up' if patience else f'none within {wait}s'
                unlisted = ''.join(f'; {why}' for why in rejected.values() if why.endswith(UNLISTED) or 'refusing ' in why)
                paid = f'; Blacksmith: {on_demand.why}' if on_demand and on_demand.why else ''
                paid += f'; free runners: {free_why}' if free_why else ''
                only = f' among {", ".join(sorted(among))}' if among is not None else ''
                raise V.SetupError(f'no usable {pool} runner{only}: {spent} (need {need}s of lease); last: {last}; '
                                   f'rejected {len(rejected)}{unlisted}{paid}')
            if patience:
                patience.idle(30)
            else:
                time.sleep(30)
    finally:
        end_unclaimed(started, log)
