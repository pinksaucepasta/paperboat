"""The device-smoke checks (tools/device-smoke) run unchanged against a cell's own machines, and what they print as golden steps.

Two ways to run one, both with the smoke script as it is:
  on_device   the scripts are copied to the machine and run there (`python3 local_access.py --controller local`): the
              smoke suite's own way for a Unix machine that is the controller;
  from_here   run from the controller (this host) with the machine named by ssh, or, for a Windows machine, by
              SMOKE_WINDOWS_SSH + PB_SMOKE_WINDOWS_PB (tools/device-smoke/winhost.py) as g06 does.
A script prints `PASS <check>` / `FAIL <check>: <why>` lines or one JSON receipt; `Report` reads them, `Lazy` runs a script
once, at the first step that needs it, and every later step of the group reads the same answer."""
import io
import os
import re
import shlex
import subprocess
import sys
import tarfile

from e2e.core import config, verdict as V
from e2e.fixtures import bundlecache
from e2e.suites.golden import common
from e2e.platforms.container import ContainerDevice

LINE = re.compile(r'^(PASS|FAIL) (\S.*)$')
SECRET = re.compile(r'pbat_[A-Za-z0-9_-]+|pbr_[a-z0-9_]+')
KEPT = 2500  # characters of a script's output a failing step shows


class Report:
    """The checks a smoke script printed: name -> (passed, detail), in the order printed."""

    def __init__(self, text, code=None):
        self.text, self.code = SECRET.sub('<redacted>', text), code
        self.checks = []
        for line in self.text.splitlines():
            found = LINE.match(line.strip())
            if found:
                # A PASS line is only its name (it may hold ': ', as 'no rule: the member is refused'); a FAIL line is
                # `<name>: <why>`, the name ending at the first ': '.
                name, _, detail = (found[2], '', '') if found[1] == 'PASS' else found[2].partition(': ')
                self.checks.append((name.strip(), found[1] == 'PASS', detail))

    @classmethod
    def local_access(cls, text, code=None):
        """local_access.py prints `PASS local-access:<check>:<from>-><to> 12.3s  <title>`."""
        report = cls(text, code)
        report.checks = [(re.match(r'local-access:([^:\s]+)', name)[1], ok, detail)
                         for name, ok, detail in report.checks if name.startswith('local-access:')]
        return report

    def find(self, prefix):
        """The printed check named `prefix`, else the first one whose name starts with it, or None. A FAIL line's name may
        hold ': ' too, so its `name: why` is tried last."""
        return (next((check for check in self.checks if check[0] == prefix), None)
                or next((check for check in self.checks if check[0].startswith(prefix)), None)
                or next((check for check in self.checks if not check[1] and f'{check[0]}: {check[2]}'.startswith(prefix)), None))

    def failed(self):
        return [name for name, ok, _ in self.checks if not ok]

    def judge(self, t, prefix):
        """The golden assertion for one smoke check: it ran and passed."""
        found = self.find(prefix)
        t.check(found, f'the smoke check {prefix!r} did not run (exit {self.code}); its output ends: {self.text[-KEPT:]!r}')
        t.check(found[1], f'the smoke check {prefix!r} failed: {found[2] or self.text[-KEPT:]!r}')

    def judge_all(self, t, ignore=()):
        """No printed check failed (except those starting with a prefix in `ignore`: checks that need a fixture the cell does
        not make), and the script said so itself (RESULT) and exited as its checks did."""
        failed = [name for name in self.failed() if not name.startswith(tuple(ignore))]
        t.check(not failed, f'smoke checks failed: {failed}')
        t.check(self.text.count('RESULT ') == 1 and (self.code == 0 or self.failed()),
                f'the script did not end with its RESULT line (exit {self.code}): {self.text[-KEPT:]!r}')


class Lazy:
    """A script run once, when the first step of its group asks; a failed run is every later step's failure too."""

    def __init__(self, make):
        self.make, self.done, self.problem = make, None, None

    def get(self):
        if self.problem:
            raise V.CheckFailed(self.problem)
        if self.done is None:
            try:
                self.done = self.make()
            except Exception as error:  # any failure: a later step must not run the script (or make its fixtures) again
                self.problem = f'{type(error).__name__}: {error}'
                raise
        return self.done


def archive():
    """The smoke scripts as one gzipped tar (every .py and .sh of tools/device-smoke, as stage_scripts sends them)."""
    files = [(path.name, path) for path in sorted(config.DEVICE_SMOKE.iterdir())
             if path.suffix in ('.py', '.sh')]

    def make():
        buffer = io.BytesIO()
        with tarfile.open(fileobj=buffer, mode='w:gz') as tar:
            for arcname, path in files:
                tar.add(path, arcname=arcname)
        return buffer.getvalue()
    return bundlecache.cached('smoke-scripts', files, make)


def stage(device):
    """Copy the scripts to the device; the directory they are in."""
    directory = device.path(device.workdir, 'ds')
    package = device.path(device.workdir, 'ds.tgz')
    device.write(package, archive())
    device.sh(f'rm -rf {shlex.quote(directory)} && mkdir -p {shlex.quote(directory)} && tar xzf {shlex.quote(package)} '
              f'-C {shlex.quote(directory)}', timeout=180).ok()
    return directory


def on_device(device, directory, script, *args, timeout=900):
    """`python3 script args` in the staged directory on the device; a Report parse of what it printed is up to the caller."""
    words = ' '.join(shlex.quote(str(word)) for word in (script, *args))
    return device.sh(f'cd {shlex.quote(directory)} && python3 {words}', timeout=timeout)


def windows_environment(device):
    """What winhost.py needs to reach pb.exe on this cell's Windows machine (g06 does the same)."""
    return dict(os.environ, SMOKE_WINDOWS_SSH=device.host.alias, SMOKE_WINDOWS_PASSWORD='',
                PB_SMOKE_WINDOWS_PB=device.exe())


def from_here(script, *args, environment=None, timeout=900):
    """The script run on this host; -> (exit code, stdout + stderr)."""
    done = subprocess.run([sys.executable, str(config.DEVICE_SMOKE / script), *map(str, args)], capture_output=True,
                          text=True, timeout=timeout, env=environment or dict(os.environ), cwd=config.DEVICE_SMOKE,
                          stdin=subprocess.DEVNULL, check=False)
    return done.returncode, done.stdout + done.stderr


def ssh_prefix(device):
    """`ssh <options> <host>` for the device, the --owner-cmd / --member-cmd of the smoke scripts that name machines by it."""
    inside = device.exec_words() if isinstance(device, ContainerDevice) else []
    return shlex.join(device.host.argv('')[:-1] + inside)


def receipt(text):
    """The JSON receipt a smoke script printed last, or {}."""
    try:
        value = common.document(text)
    except AssertionError:
        return {}
    return value if isinstance(value, dict) else {}
