"""The control transport to a pool host: plain ssh, never through pb."""
import re
import shlex
import subprocess
import threading
import time

from e2e.core import verdict as V
from e2e.platforms import guard
from e2e.platforms.base import Proc, Result

# What sshd's pam_nologin answers a login with while the machine is shutting down. Only this exact refusal, with ssh's
# own exit 255, counts as the host going away; every other failure is the command's own.
POWERING_OFF = 'System is going down. Unprivileged users are not permitted to log in anymore.'

OPTIONS = ['-o', 'BatchMode=yes', '-o', 'ConnectTimeout=20', '-o', 'ServerAliveInterval=30',
           '-o', 'StrictHostKeyChecking=accept-new']


class SshHost:
    def __init__(self, alias, options=(), claimed_as=None):
        """claimed_as: the golden machine this host was claimed as (fixtures/pool.golden_host). Without it nothing
        destructive runs here; and a lane host cannot be addressed at all."""
        guard.refuse_lane_alias(alias)
        self.claimed_as, self.identity_confirmed = claimed_as, False
        self.alias = alias
        self.options = [*OPTIONS, *options]

    def argv(self, command, tty=False):
        # -e none: a test types pb's own detach keys (Enter ~ .); this ssh must pass them on, not disconnect itself.
        return ['ssh', *self.options, *(['-tt', '-e', 'none'] if tty else []), self.alias, command]

    def run(self, command, timeout=60, input=None):
        """command is one remote shell string. A timeout is code 124, a lost connection is ssh's 255."""
        started = time.monotonic()
        data = input.encode() if isinstance(input, str) else input
        try:
            done = subprocess.run(self.argv(command), input=data, capture_output=True, timeout=timeout, check=False,
                                  **({} if data is not None else {'stdin': subprocess.DEVNULL}))
            code, out, err = done.returncode, done.stdout, done.stderr
        except subprocess.TimeoutExpired as error:
            code, out, err = 124, error.stdout or b'', (error.stderr or b'') + f'\ntimed out after {timeout}s'.encode()
        if code == 255 and POWERING_OFF.encode() in err:
            raise V.SetupError(f'{self.alias} is shutting down (ssh refused the login: "{POWERING_OFF}")')
        return Result(code, out.decode(errors='replace'), err.decode(errors='replace'),
                      time.monotonic() - started, command)

    def probe(self):
        return 'pb-probe-ok' in self.run('echo pb-probe-ok', timeout=40).stdout

    def copy_to(self, source, destination, timeout=1200):
        """scp one file to the host (used where there is no gzip pipe, i.e. Windows)."""
        done = subprocess.run(['scp', '-q', *self.options, str(source), f'{self.alias}:{destination}'],
                              capture_output=True, timeout=timeout, check=False, stdin=subprocess.DEVNULL)
        return Result(done.returncode, done.stdout.decode(errors='replace'), done.stderr.decode(errors='replace'),
                      0.0, f'scp {source} {destination}')

    @staticmethod
    def quote(argv):
        return ' '.join(shlex.quote(str(part)) for part in argv)


class SshProc(Proc):
    def __init__(self, argv, command, log):
        self.command, self.log, self.started = command, log, time.monotonic()
        self.process = subprocess.Popen(argv, stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
        self.output = bytearray()
        self.consumed = 0
        self.logged = False
        self.reader = threading.Thread(target=self._read, daemon=True)
        self.reader.start()

    def _read(self):
        while chunk := self.process.stdout.read1(65536):
            self.output += chunk
            if len(self.output) > 8_000_000:  # a runaway process must not fill the controller
                break

    def text(self):
        return bytes(self.output).decode(errors='replace')

    def expect(self, regex, timeout):
        """Matches only output after the previous match, so an old line never satisfies a new wait."""
        deadline = time.monotonic() + timeout
        while True:
            ended = not self.reader.is_alive()
            text = self.text()
            match = re.compile(regex).search(text, self.consumed)
            if match:
                self.consumed = match.end()
                return match
            if ended or time.monotonic() >= deadline:
                reason = 'the process ended' if ended else f'{timeout}s passed'
                self._record(-1)
                raise V.CheckFailed(f'{reason} without {regex!r}: {self.command}\n{text[-3000:]}')
            time.sleep(0.05)

    def send(self, text):
        self.process.stdin.write(text.encode() if isinstance(text, str) else text)
        self.process.stdin.flush()

    def close_stdin(self):
        self.process.stdin.close()

    def _record(self, code):
        if not self.logged:
            self.logged = True
            self.log(Result(code, self.text(), '', time.monotonic() - self.started, self.command))

    def kill(self):
        if self.process.poll() is None:
            self.process.kill()
        self.process.wait()
        self.reader.join(5)
        self._record(self.process.returncode)

    def wait(self, timeout):
        try:
            code = self.process.wait(timeout)
        except subprocess.TimeoutExpired:
            self.kill()
            raise V.CheckFailed(f'still running after {timeout}s: {self.command}\n{self.text()[-3000:]}') from None
        self.reader.join(5)
        result = Result(code, self.text(), '', time.monotonic() - self.started, self.command)
        self._record(code)
        return result
