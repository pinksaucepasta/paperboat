"""The one driver interface: every platform (linux, macos, windows, container) is a Device.

Tests use only the "test API" in e2e/README.md. `sh` is the control transport (ssh, or ssh + docker exec): it never
goes through pb. A platform implements `sh`, `spawn_pb` and the lifecycle members; POSIX platforms inherit the rest
from PosixDevice.
"""
import abc
import base64
from dataclasses import dataclass
import functools
import json
from pathlib import Path
import re
import secrets
import shlex
import time

from e2e.core import verdict as V
from e2e.platforms import guard

LIMIT = 2_000_000  # bytes kept per collected stream: the newest ones
LISTED = 1000      # entries named per leftover directory
REMOVALS = {'uninstall': 'pb uninstall', 'purge': "the harness's purge"}  # pb's logs are saved before each
GONE_BY = 30       # Linux, macOS: seconds after `pb uninstall` returned by which nothing of pb may be left
SESSIONS_END = 10  # Windows: seconds the processes of sessions the harness itself just ended may take to be gone
MACHINE_ID = re.compile(r'machine_[0-9a-f-]{36}')
NAME = re.compile(r'[a-z0-9][a-z0-9-]{0,62}')


@dataclass
class Result:
    code: int
    stdout: str
    stderr: str
    seconds: float = 0.0
    command: str = ''
    installer_sha256: str = ''  # of the published installer script that ran (install_published only)

    def ok(self):
        if self.code != 0:
            raise V.CheckFailed(f'exit {self.code}: {self.command[:1000]}\n{self.stdout[-3000:]}\n{self.stderr[-3000:]}')
        return self

    @property
    def output(self):
        return self.stdout + self.stderr

    def json(self):
        """The last JSON object pb printed (receipts may follow other lines)."""
        try:
            return json.loads(self.stdout)
        except ValueError:
            value = last_object(self.stdout) or last_object(self.stderr)
            if not value:
                raise V.CheckFailed(f'no JSON object in the output of {self.command[:500]} (exit {self.code}): '
                                    f'{self.output[-2000:]}') from None
            return value


def last_object(text):
    """The last JSON object that starts on a line, also when it is pretty-printed over many lines."""
    decoder, found, skip_to = json.JSONDecoder(), {}, 0
    for match in re.finditer(r'(?m)^[ \t]*\{', text):
        start = match.end() - 1
        if start < skip_to:
            continue
        try:
            value, end = decoder.raw_decode(text, start)
        except ValueError:
            continue
        if isinstance(value, dict):
            found, skip_to = value, end
    return found


class Proc(abc.ABC):
    """A long-running pb. The device's cleanup kills it."""

    @abc.abstractmethod
    def expect(self, regex, timeout):
        """The re.Match once output after the previous match matches; CheckFailed at the deadline."""

    @abc.abstractmethod
    def send(self, text): pass

    @abc.abstractmethod
    def kill(self): pass

    @abc.abstractmethod
    def wait(self, timeout):
        """-> Result"""

    @abc.abstractmethod
    def text(self):
        """Everything printed so far."""


def _saves_logs_first(what, method):
    @functools.wraps(method)
    def saving(device, *args, **kwargs):
        device.save_logs_before(what)
        return method(device, *args, **kwargs)
    return saving


def _removes_pb(method):
    @functools.wraps(method)
    def uninstalling(device, *args, **kwargs):
        device.pb_installs.pop(getattr(device, 'user', None), None)
        done = method(device, *args, **kwargs)
        device.uninstall_returned = time.monotonic()
        return done
    return uninstalling


class Device(abc.ABC):
    os = ''            # linux | macos | windows | container
    platform = ''      # the e2e platform id: linux, macos, windows, debian, ubuntu, alpine
    label = ''         # role-host: what the transcript and the evidence files call it
    name = ''          # the pb machine name once paired
    machine_id = ''

    def __init_subclass__(cls, **kwargs):
        """Every platform's uninstall, purge and cleanup is guarded where it is defined: none can be left out. So is
        the note that pb is no longer installed once anyone, a row's own step included, ran uninstall, and the saving
        of pb's logs before any uninstall or purge."""
        super().__init_subclass__(**kwargs)
        for name in guard.DESTRUCTIVE:
            method = cls.__dict__.get(name)
            if method and not getattr(method, '__isabstractmethod__', False):
                if name == 'uninstall':
                    method = _removes_pb(method)
                if name in REMOVALS:  # before the install is forgotten: what there is to save depends on it
                    method = _saves_logs_first(REMOVALS[name], method)
                setattr(cls, name, guard.wipes(method))

    def __init__(self, label, platform, log=lambda result: None):
        self.label, self.platform, self._log = label, platform, log
        self._procs, self._servers, self._workdir = [], {}, None
        self._offline = None  # what go_offline stopped, until come_online
        # whose pb installs are fully in place: {user (None: the device's own): pb path}; an install that exits 0 adds
        # one, pb uninstall removes it. What cleanup holds `pb uninstall` to account for (fixtures/uninstall.py).
        self.pb_installs = {}
        self.uninstall_returned = 0.0     # time.monotonic() when the last uninstall() returned
        self.uninstall_note = ''          # what it reported about finishing, where it finishes later
        self.uninstall_status = ''        # the content of the product's own status file, where it writes one
        self.uninstall_reported_left = []  # what the product itself said it left
        self.stopped_at = None  # time.monotonic() when go_offline's stop command returned
        # (what, text): something the product did that must reach the result even if a later step recovers
        self.record_problem = lambda what, text: None

    @property
    def is_windows(self):
        return self.os == 'windows'

    # ---- transport
    @abc.abstractmethod
    def sh(self, script, timeout=60, input=None, env=None) -> Result:
        """POSIX sh (PowerShell on windows), as the user pb is installed for. Never raises on non-zero."""

    @abc.abstractmethod
    def pb(self, *args, timeout=60, input=None, env=None) -> Result: pass

    @abc.abstractmethod
    def spawn_pb(self, *args, pty=False) -> Proc: pass

    def terminal(self, remote):
        """`remote` on a real pty, as a person's terminal window (platforms/terminal.py)."""
        from e2e.platforms import terminal  # it builds on ssh.py, which builds on this module
        return terminal.open_terminal(self, remote)

    # ---- argv that runs on this device through `pb exec <name> -- ...`
    @abc.abstractmethod
    def shell(self, script) -> list:
        """sh -c on POSIX; powershell -Command on windows (the test writes PowerShell there)."""

    @abc.abstractmethod
    def echo(self, text) -> list: pass

    @abc.abstractmethod
    def exit_with(self, code) -> list: pass

    # ---- files
    @property
    @abc.abstractmethod
    def workdir(self) -> str:
        """A fresh directory on the device for this cell; cleanup removes it."""

    @abc.abstractmethod
    def path(self, *parts) -> str: pass

    @abc.abstractmethod
    def write(self, path, data: bytes): pass

    @abc.abstractmethod
    def read(self, path) -> bytes: pass

    @abc.abstractmethod
    def exists(self, path) -> bool: pass

    @abc.abstractmethod
    def sha256(self, path) -> str: pass

    # ---- fixture web server
    @abc.abstractmethod
    def serve_http(self, body) -> int:
        """A web server answering every GET with `body` on a free loopback port, listening when this returns."""

    @abc.abstractmethod
    def stop_http(self, port): pass

    # ---- lifecycle
    @abc.abstractmethod
    def install_build(self, manifest) -> Result:
        """Install the build under test (manifest: path of its manifest.json) the way a user's install leaves it."""

    @abc.abstractmethod
    def pair(self, name, token) -> Result:
        """Pair as `name`. The token goes on stdin or in a 0600 file, never in argv or logs. Sets self.name."""

    def service(self, action) -> dict:
        """`pb service <action> --json`; a refused or incomplete action is CheckFailed."""
        result = self.pb('service', action, '--json', timeout=240).ok()
        return result.json()

    def daemon_stop(self):
        self.service('stop')

    def daemon_start(self):
        self.service('start')

    def daemon_restart(self):
        self.service('restart')

    def clean_stop(self, then=None):
        """The stop a user does: `pb service stop`. then(stopped_at) runs the moment it returns, so a bound measured
        from the stop is real. daemon_start() brings it back."""
        self.daemon_stop()
        self.stopped_at = time.monotonic()
        if then:
            then(self.stopped_at)

    # ---- switched off
    def go_offline(self, timeout=45, then=None):
        """Every Paperboat service, unit and process on this machine stops, as on a machine that is switched off (the
        host itself stays up). Verified by listing what still runs. come_online() brings the same set back; cleanup()
        does so before uninstalling. daemon_stop() is something else: the user's `pb service stop`.
        then(stopped_at) runs the moment the stop command returns, before the verification here, so a bound measured
        from the stop is real."""
        if self._offline is not None:
            if then:
                then(self.stopped_at)
            return
        services = self._services()
        if not services:
            raise V.SetupError(f'{self.label}: no running Paperboat service found, nothing to switch off')
        self._offline = services
        self._stop_services(services)
        self.stopped_at = time.monotonic()
        if then:
            then(self.stopped_at)
        remaining = self._until_stopped(timeout)
        if remaining:
            self._kill_processes()
            remaining = self._until_stopped(15)
        if not remaining:
            time.sleep(5)  # a service manager that restarts what was stopped does so within seconds
            remaining = self.running()
        if remaining:
            raise V.SetupError(f'{self.label}: still running after switching everything off: {remaining}')
        self._log(Result(0, 'offline: stopped ' + ', '.join(services), '', 0.0, 'go_offline'))

    def host_state(self) -> dict:
        """paperboatd's host child (`pb daemon __host`) as the service manager and the process table see it:
        {'pid': its live process, 0 when paperboatd or the child does not run; 'detail': what was read}.
        `pb service status` cannot say this: its `status` asks the daemon only, and discovery's G-25 macOS copy 2 said
        running with host_services_running true while hostd had no process."""
        raise NotImplementedError

    def come_online(self, timeout=90):
        """Start what go_offline() stopped; CheckFailed when it does not come back."""
        if self._offline is None:
            return
        services = self._offline
        self._start_services(services)
        deadline = time.monotonic() + timeout
        while True:
            missing = self._not_started(services)
            if not missing:
                break
            if time.monotonic() >= deadline:
                raise V.CheckFailed(f'{self.label}: did not come back within {timeout}s: {missing}')
            time.sleep(3)
        self._offline = None

    def _start_failed(self, result, diagnostics):
        """A start command that exited non-zero is not decided here (come_online's deadline decides whether the
        services come back), but it is never lost: the command, its output and the service's own status and logs, read
        at once, go into the result."""
        try:
            detail = self.sh(diagnostics, timeout=150).output[-60_000:]
        except Exception as problem:
            detail = f'could not read the service status: {type(problem).__name__}: {problem}'
        self.record_problem('service start failed', f'$ {result.command}\nexit {result.code}\n{result.output[-4000:]}\n'
                            f'--- status and logs ---\n{detail}')

    def _until_stopped(self, timeout):
        deadline = time.monotonic() + timeout
        while True:
            remaining = self.running()
            if not remaining or time.monotonic() >= deadline:
                return remaining
            time.sleep(2)

    @abc.abstractmethod
    def running(self) -> list:
        """The Paperboat services and processes running now."""

    @abc.abstractmethod
    def _services(self) -> list:
        """The running Paperboat services, in the words _stop_services and _start_services take."""

    @abc.abstractmethod
    def _stop_services(self, services): pass

    @abc.abstractmethod
    def _start_services(self, services): pass

    @abc.abstractmethod
    def _not_started(self, services) -> list: pass

    @abc.abstractmethod
    def _kill_processes(self): pass

    def version(self) -> str:
        return self.pb('--version', timeout=60).ok().stdout.strip()

    @abc.abstractmethod
    def collect(self, directory, since):
        """Write this device's logs for the seconds since `since` into directory, bounded, no credential files."""

    def _collect(self, directory, streams, timeout=150):
        """streams: {file suffix: script}. One failing stream never costs the others."""
        directory = Path(directory)
        stem = re.sub(r'[^A-Za-z0-9._-]+', '-', self.label)
        for suffix, script in streams.items():
            try:
                result = self.sh(script, timeout=timeout)
                text = result.stdout[-LIMIT:]
                if result.code or result.stderr.strip():
                    text += f'\n--- exit {result.code}; stderr ---\n{result.stderr[-4000:]}'
            except Exception as problem:  # evidence never hides the verdict
                text = f'could not collect: {type(problem).__name__}: {problem}'
            (directory / f'{stem}.{suffix}.log').write_text(text, encoding='utf-8', errors='replace')

    @abc.abstractmethod
    def leftovers(self) -> list:
        """What an earlier or this install of pb left on the host: binary, state, services, processes."""

    @abc.abstractmethod
    def uninstall(self) -> Result:
        """`pb uninstall` as the user would; code 0 when there is nothing installed."""

    @abc.abstractmethod
    def cleanup(self):
        """Processes, servers, workdir, then pb itself. Raises with what was left behind."""

    # ---- what cleanup's uninstall check asks of every platform (fixtures/uninstall.py)
    def installed(self, user=None):
        """pb is fully installed (an installer or `pb install` exited 0), for `user` where a box has several."""
        self.pb_installs[user] = self.pb_path

    def answers(self):
        """The machine itself, not pb, answers."""
        return self.host.probe()

    def open_sessions(self):
        """pb processes the test started through this driver that still run."""
        return sum(1 for proc in self._procs
                   if getattr(proc, 'process', None) is not None and proc.process.poll() is None)

    def forget_offline(self):
        self._offline = None

    # ---- pb's logs before anything removes them (fixtures/removal_logs.py)
    keep_logs = None  # set by the claim: callable(device, what, force=False)
    logs_saved = False

    def save_logs_before(self, what, force=False):
        if self.keep_logs:
            self.keep_logs(self, what, force=force)

    def logs_survive(self):
        """Is there still a machine to read once pb is removed?"""
        return True

    def logs_reachable(self):
        return self.answers()

    def has_pb_state(self):
        return bool(self.leftovers())

    # ---- what counts as left behind: only what can break or change a fresh install (services, tasks, drivers, rules,
    # PATH and registry entries, state and config the next install reads). Plain logs do not: a directory that holds
    # nothing but plain log files is not a leftover, and each such file is recorded as `ignored plain log: <path>`.
    ignored_log = None  # set by the claim: callable(path), the evidence line

    def files_under(self, path):
        """The non-directory entries under `path` (the path itself when it is a file), one per item; a link is
        `link:<path>`. Only reads. Raises when it cannot be read."""
        raise NotImplementedError

    def without_plain_logs(self, found, path_of=lambda line: line[len('state '):].strip()):
        """`found` (leftover lines) without the `state` directories that hold plain log files only. A directory that
        cannot be read, is empty, or holds any other file stays in: nothing is excused unless it is shown."""
        kept = []
        for line in found:
            if line.startswith('state '):
                try:
                    files = self.files_under(path_of(line))
                except Exception:
                    files = []
                if files and all(is_plain_log(file) for file in files):
                    for file in files:
                        if self.ignored_log:
                            self.ignored_log(file)
                    continue
            kept.append(line)
        return kept

    def removal_streams(self, since):
        """{name: callable(seconds) -> (text, why it failed or '')}, read only (platforms/pblogs.py)."""
        return {}

    def uninstall_installs(self):
        """[(who, Result)]: `pb uninstall` for what is installed, as the user who installed it."""
        return [('', self.uninstall())]

    @abc.abstractmethod
    def remaining_after_uninstall(self, sessions=0):
        """The leftovers once `pb uninstall` has finished all it does. sessions: how many of the test's own pb processes
        the harness ended just before. Only reads."""

    @abc.abstractmethod
    def listing(self, leftovers):
        """File names under the leftover directories, for the evidence. Only reads."""

    def wait_after_uninstall(self):
        """Linux and macOS: nothing may be left GONE_BY seconds after `pb uninstall` returned; that is when it is read."""
        delay = self.uninstall_returned + GONE_BY - time.monotonic()
        if delay > 0:
            time.sleep(delay)

    def _kill_procs(self):
        left = []
        for proc in self._procs:
            try:
                proc.kill()
            except Exception as problem:
                left.append(f'process: {problem}')
        self._procs = []
        return left


PLAIN_LOG = re.compile(r'(?i)\.(log|dmp)$|\.log\.(\d+|gz)$')


def is_plain_log(path):
    """A log or a crash dump by its name: nothing a later install reads. A link, whatever its name, is not one."""
    return not path.startswith('link:') and bool(PLAIN_LOG.search(path.strip()))


class PosixDevice(Device):
    """File and command helpers for a POSIX shell. Needs only sh, coreutils and base64 (a stock image has them)."""
    pb_path = 'pb'  # a shell word, already quoted
    find = 'find'  # how a leftover directory is listed (a host's root-only ones need sudo)

    def files_under(self, path):
        done = self.sh(f'{self.find} {shlex.quote(path)} -type l -exec echo link:{{}} \\; -o ! -type d -print', timeout=60)
        if done.code:
            raise RuntimeError(f'cannot list {path}: {done.output[-200:]}')
        return [line for line in done.stdout.splitlines() if line.strip()]

    def listing(self, leftovers):
        paths = [re.sub(r' \d+ entries$', '', line.split(' ', 1)[1]) for line in leftovers
                 if line.startswith(('state ', 'unit ', 'binary '))]
        if not paths:
            return 'no directory among the leftovers'
        return self.sh(f'for d in {" ".join(map(shlex.quote, paths))}; do echo "== $d"; '
                       f'{self.find} "$d" 2>&1 | head -n {LISTED}; done', timeout=90).output

    def pb(self, *args, timeout=60, input=None, env=None):
        command = self.pb_path + ''.join(' ' + shlex.quote(str(arg)) for arg in args)
        return self.sh(command, timeout=timeout, input=input, env=env)

    def piped_installer(self, url, options='', environment=None, **how):
        """`curl -fsSL URL | sh`, the published one-liner. `tee` keeps exactly what sh was fed long enough to hash it,
        so the result names the installer revision whether or not the install worked; the exit code stays sh's."""
        copy = f'/tmp/pbe2e-installer-{secrets.token_hex(4)}.sh'
        suffix = f' -s -- {options}' if options else ''
        result = self.sh(f'curl -fsSL {shlex.quote(url)} | tee {copy} | sh{suffix}', timeout=900, env=environment, **how)
        hashed = self.sh(f'[ -s {copy} ] && {{ sha256sum {copy} 2>/dev/null || shasum -a 256 {copy}; }}; rm -f {copy}',
                         timeout=60, **how).stdout.split()
        result.installer_sha256 = hashed[0] if hashed else ''
        return result

    def shell(self, script):
        return ['sh', '-c', script]

    def echo(self, text):
        return ['echo', text]

    def exit_with(self, code):
        return ['sh', '-c', f'exit {int(code)}']

    @property
    def workdir(self):
        if self._workdir is None:
            self._workdir = self.sh('mktemp -d "${HOME}/pbe2e.XXXXXX"').ok().stdout.strip()
        return self._workdir

    def remove_workdir(self):
        if self._workdir:
            self.sh('rm -rf -- ' + shlex.quote(self._workdir)).ok()
            self._workdir = None

    def path(self, *parts):
        return '/'.join(str(part) for part in parts)

    def write(self, path, data):
        data = data.encode() if isinstance(data, str) else data
        self.sh(f'base64 -d > {shlex.quote(path)}', input=base64.b64encode(data).decode(), timeout=300).ok()

    def read(self, path):
        return base64.b64decode(self.sh(f'base64 < {shlex.quote(path)}', timeout=300).ok().stdout)

    def exists(self, path):
        return self.sh(f'test -e {shlex.quote(path)}').code == 0

    def sha256(self, path):
        quoted = shlex.quote(path)
        script = (f'if command -v sha256sum >/dev/null 2>&1; then sha256sum {quoted}; else shasum -a 256 {quoted}; fi')
        return self.sh(script, timeout=300).ok().stdout.split()[0]
