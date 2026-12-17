"""The control transport to a pool host: plain ssh, never through pb."""
import hashlib
import os
from pathlib import Path
import re
import shlex
import subprocess
import tempfile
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

# One master ssh per host on this controller (ControlMaster=auto: the jump leg, ssh -W through the pool jump, is
# opened once per host instead of once per command, and idles out after 10 minutes). The socket sits in a private,
# short-named directory (a unix socket path is capped at ~104 bytes) under /tmp, shared by every cell process of
# this user; it is keyed by the host identity — alias plus the options that pick its configuration (a Modal
# sandbox's -F file) — so different hosts never share a master and one host's commands always share exactly one.
CONTROL_DIR = Path(tempfile.gettempdir()) / f'.paperboat-e2e-ssh-{os.getuid()}'


def control_options(alias, options=()):
    """The connection-reuse options for `alias` with ssh `options`: ControlMaster=auto over a per-host
    ControlPath (see CONTROL_DIR), persisting 10 minutes idle. Host key checking stays OPTIONS' above; ssh
    itself replaces a dead master with a fresh connection on the next command."""
    CONTROL_DIR.mkdir(parents=True, exist_ok=True)
    CONTROL_DIR.chmod(0o700)
    key = hashlib.sha256('\0'.join([str(alias), *[str(option) for option in options]]).encode()).hexdigest()[:16]
    return ['-o', 'ControlMaster=auto', '-o', f'ControlPath={CONTROL_DIR / key}',
            '-o', 'ControlPersist=600']


# The shared jump host sometimes refuses one channel while it is busy (five cells in one second on 2026-12-02): ssh itself
# fails at once, with exit 255, and the remote command was never started. Only this exact refusal is asked again.
REFUSED = (b'channel 0: open failed: administratively prohibited: open failed', b'stdio forwarding failed')
REFUSED_RETRIES = 5
REFUSED_BACKOFF = 2
REFUSED_WITHIN = 10  # seconds: a refusal comes at once; a command that ran for long and ended so was started


# ssh could not open the session at all (the host or the jump host refused or reset the connection, or never sent its banner):
# the remote command was never started, so asking again repeats nothing. A drop in the middle of a session is not here.
CONNECT_FAILED = (b'ssh: connect to host', b'open failed: connect failed', b'during banner exchange', b'kex_exchange_identification')
CONNECT_BACKOFF = (2, 5, 10)  # seconds before each of the three asks


def connect_failed(code, err):
    return code == 255 and any(text in err for text in CONNECT_FAILED)


def refused_channel(code, err, seconds):
    """ssh's own refusal of the channel, before anything ran on the host."""
    return code == 255 and seconds < REFUSED_WITHIN and all(text in err for text in REFUSED)


def run_argv(argv, data, timeout, log=lambda text: None):
    """(code, stdout, stderr) of one ssh command line, as bytes; a timeout is code 124. A refused channel is retried up
    to REFUSED_RETRIES times, REFUSED_BACKOFF s apart; a connection that never opened up to three times, CONNECT_BACKOFF
    apart; no other failure is."""
    connects = 0
    for attempt in range(REFUSED_RETRIES + 1):
        started = time.monotonic()
        try:
            done = subprocess.run(argv, input=data, capture_output=True, timeout=timeout, check=False,
                                  **({} if data is not None else {'stdin': subprocess.DEVNULL}))
            code, out, err = done.returncode, done.stdout, done.stderr
        except subprocess.TimeoutExpired as error:
            return 124, error.stdout or b'', (error.stderr or b'') + f'\ntimed out after {timeout}s'.encode()
        if refused_channel(code, err, time.monotonic() - started) and attempt < REFUSED_RETRIES:
            log(f'ssh {argv[-2] if len(argv) > 1 else ""}: the jump host refused the channel, asking again '
                f'({attempt + 1}/{REFUSED_RETRIES})')
            time.sleep(REFUSED_BACKOFF)
        elif connect_failed(code, err) and connects < len(CONNECT_BACKOFF):
            log(f'ssh {argv[-2] if len(argv) > 1 else ""}: no connection, asking again ({connects + 1}/{len(CONNECT_BACKOFF)})')
            time.sleep(CONNECT_BACKOFF[connects])
            connects += 1
        else:
            return code, out, err
    return code, out, err


class SshHost:
    def __init__(self, alias, options=(), claimed_as=None):
        """claimed_as: the golden machine this host was claimed as (fixtures/pool.golden_host). Without it nothing
        destructive runs here; and a lane host cannot be addressed at all."""
        guard.refuse_lane_alias(alias)
        self.claimed_as, self.identity_confirmed = claimed_as, False
        self.alias = alias
        self.options = [*OPTIONS, *control_options(alias, options), *options]

    def argv(self, command, tty=False):
        if not tty:
            return ['ssh', *self.options, self.alias, command]
        # A pty session opens its own connection (ssh takes an option's first value, so ControlPath=none wins): through
        # the shared master, a terminal fed from a pipe lost every keystroke after its first line, so sudo never got the
        # typed password (golden G-33 macOS 2026-12-17; reproduced on a Mac, and gone without the master).
        # -e none: a test types pb's own detach keys (Enter ~ .); this ssh must pass them on, not disconnect itself.
        return ['ssh', '-o', 'ControlPath=none', *self.options, '-tt', '-e', 'none', self.alias, command]

    def run(self, command, timeout=60, input=None):
        """command is one remote shell string. A timeout is code 124, a lost connection is ssh's 255."""
        started = time.monotonic()
        data = input.encode() if isinstance(input, str) else input
        code, out, err = run_argv(self.argv(command), data, timeout)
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
        self.argv, self.killed = argv, False
        self.process = self._start()
        self.output = bytearray()
        self.consumed = 0
        self.logged = False
        self.reader = threading.Thread(target=self._run, daemon=True)
        self.reader.start()

    def _start(self):
        return subprocess.Popen(self.argv, stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)

    def _run(self):
        """_read, with ssh started again when it could not open the session, as run_argv does for commands: a pty
        session opens its own connection through the jump host (SshHost.argv), which refuses channels when busy."""
        connects = 0
        for attempt in range(REFUSED_RETRIES + 1):
            started, mark = time.monotonic(), len(self.output)
            self._read()
            code, said = self.process.wait(), bytes(self.output[mark:])
            if refused_channel(code, said, time.monotonic() - started) and attempt < REFUSED_RETRIES:
                time.sleep(REFUSED_BACKOFF)
            elif connect_failed(code, said) and connects < len(CONNECT_BACKOFF):
                time.sleep(CONNECT_BACKOFF[connects])
                connects += 1
            else:
                return
            if self.killed:
                return
            self.process = self._start()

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
        self.killed = True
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
