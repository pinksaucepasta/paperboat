"""The control transport to a lab host: plain ssh, never through pb."""
import shlex
import subprocess
import time

from e2e.platforms.base import Result

OPTIONS = ['-o', 'BatchMode=yes', '-o', 'ConnectTimeout=15', '-o', 'ServerAliveInterval=30',
           '-o', 'StrictHostKeyChecking=accept-new']


class SshHost:
    def __init__(self, alias, options=()):
        self.alias = alias
        self.options = [*OPTIONS, *options]

    def argv(self, command, tty=False):
        return ['ssh', *self.options, *(['-tt'] if tty else []), self.alias, command]

    def run(self, command, timeout=60, input=None):
        """command is one remote shell string. A timeout is code 124, a lost connection is ssh's 255."""
        started = time.monotonic()
        data = input.encode() if isinstance(input, str) else input
        try:
            done = subprocess.run(self.argv(command), input=data, capture_output=True, timeout=timeout, check=False,
                                  **({} if data is not None else {'stdin': subprocess.DEVNULL}))
            code, out, err = done.returncode, done.stdout, done.stderr
        except subprocess.TimeoutExpired as error:
            code, out, err = 124, error.stdout or b'', (error.stderr or b'') + b'\ncontroller timeout'
        return Result(code, out.decode(errors='replace'), err.decode(errors='replace'),
                      time.monotonic() - started, command)

    def probe(self, command='echo pb-probe-ok'):
        return 'pb-probe-ok' in self.run(command, timeout=30).stdout

    @staticmethod
    def quote(argv):
        return ' '.join(shlex.quote(str(part)) for part in argv)
