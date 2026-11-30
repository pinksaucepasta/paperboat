"""The one driver interface: every platform (linux, macos, windows, container) is a Device.

Tests use only the "test API". The runner uses "lifecycle". A platform implements the "transport" and "lifecycle"
members; POSIX platforms inherit the rest from PosixDevice.
"""
import abc
import base64
from dataclasses import dataclass
import json
import shlex

from e2e.core.outcome import not_run


@dataclass
class Result:
    code: int
    stdout: str
    stderr: str
    seconds: float = 0.0
    command: str = ''

    def ok(self):
        assert self.code == 0, f'exit {self.code}: {self.command}\n{self.stdout[-4000:]}\n{self.stderr[-4000:]}'
        return self

    def json(self):
        return json.loads(self.stdout)


class Proc(abc.ABC):
    """A long-running pb. The runner kills it after the test."""

    @abc.abstractmethod
    def expect(self, regex, timeout): """The re.Match once output matches; AssertionError at the deadline."""

    @abc.abstractmethod
    def send(self, text): pass

    @abc.abstractmethod
    def kill(self): pass

    @abc.abstractmethod
    def wait(self, timeout): """-> Result"""


class Device(abc.ABC):
    os = ''            # linux | macos | windows | container
    id = ''            # the lab's device id
    name = ''          # the pb machine name once paired

    # ---- transport (never through pb: it also decides runner faults)
    @abc.abstractmethod
    def probe(self) -> bool: """The control transport answers."""

    @abc.abstractmethod
    def sh(self, script, timeout=60, input=None, env=None) -> Result:
        """POSIX sh (PowerShell on windows), as the user pb is installed for. Never raises on non-zero."""

    @abc.abstractmethod
    def spawn_pb(self, *args, pty=False) -> Proc: pass

    # ---- lifecycle
    @abc.abstractmethod
    def install(self, release) -> Result:
        """Install pb the way a user does. release: dict(version=..., url=... or None for the public installer)."""

    @abc.abstractmethod
    def pair(self, name, token) -> Result:
        """Pair as `name`. token is a secret: pass it on stdin or a 0600 file, never in argv or logs. Sets self.name."""

    @abc.abstractmethod
    def unpair(self) -> Result: pass

    @abc.abstractmethod
    def cleanup(self):
        """Leave the host as before this run (processes, install, containers). Raises with what was left behind."""

    def second_user(self) -> 'Device':
        """This host as the lab entry's second_os_user, an unprivileged account with its own pb profile: its sh really
        runs as that user. The account exists beforehand (a driver never creates or deletes OS users). A lab entry
        without one ends the test as NOT RUN. Drivers that offer it override this."""
        not_run(f'lab capability second_os_user: device {self.id} has no second OS user')

    def collect(self, since, mode):
        """Logs for the debug bundle are gathered by e2e/core/collectors/<os>."""
        raise NotImplementedError

    # ---- test API
    @abc.abstractmethod
    def pb(self, *args, timeout=60, input=None, env=None) -> Result: pass

    @abc.abstractmethod
    def echo(self, text) -> list: """argv that prints text on this device, for `pb exec <it> -- ...`."""

    @abc.abstractmethod
    def exit_with(self, code) -> list: pass

    @property
    @abc.abstractmethod
    def workdir(self) -> str: """A fresh directory on the device for this test; the runner removes it."""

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

    @abc.abstractmethod
    def serve_http(self, body) -> int:
        """A fixture web server on a free loopback port, listening when this returns. setup_fail if it cannot start."""


class PosixDevice(Device):
    """File and command helpers for a POSIX shell. Needs only sh, coreutils and base64 (a stock image has them)."""
    pb_path = 'pb'
    _workdir = None

    def pb(self, *args, timeout=60, input=None, env=None):
        command = self.pb_path + ''.join(' ' + shlex.quote(str(arg)) for arg in args)
        return self.sh(command, timeout=timeout, input=input, env=env)

    def echo(self, text):
        return ['echo', text]

    def exit_with(self, code):
        return ['sh', '-c', f'exit {int(code)}']

    @property
    def workdir(self):
        if self._workdir is None:
            self._workdir = self.sh('mktemp -d "${TMPDIR:-/tmp}/pbe2e.XXXXXX"').ok().stdout.strip()
        return self._workdir

    def remove_workdir(self):
        if self._workdir:
            self.sh('rm -rf -- ' + shlex.quote(self._workdir))
            self._workdir = None

    def path(self, *parts):
        return '/'.join(parts)

    def write(self, path, data):
        self.sh(f'base64 -d > {shlex.quote(path)}', input=base64.b64encode(data).decode()).ok()

    def read(self, path):
        return base64.b64decode(self.sh(f'base64 < {shlex.quote(path)}').ok().stdout)

    def exists(self, path):
        return self.sh(f'test -e {shlex.quote(path)}').code == 0

    def sha256(self, path):
        quoted = shlex.quote(path)
        return self.sh(f'(sha256sum {quoted} 2>/dev/null || shasum -a 256 {quoted}) | cut -d" " -f1').ok().stdout.strip()
