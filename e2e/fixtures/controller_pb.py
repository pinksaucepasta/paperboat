"""A pb client on the controller, for the tools/device-smoke checks that run pb locally (a Unix check uses the pb of its own
HOME: ~/.local/bin/pb). The client gets a HOME of its own, signed in to the row's account; close() logs it out and removes
that HOME, with the vault password file in it."""
import json
import os
import platform
import queue
import re
import shutil
import subprocess
import tempfile
import threading
import time
from pathlib import Path

from e2e.core import verdict as V
from e2e.fixtures import build

ARCH_BINARY = {'x86_64': 'pb-linux-amd64', 'aarch64': 'pb-linux-arm64'}  # the build's Linux binaries by controller arch
APPROVAL = re.compile(r'"approval_url"\s*:\s*("(?:[^"\\]|\\.)*")')
LOGIN_SECONDS = 90


def binary_name(machine):
    name = ARCH_BINARY.get(machine)
    if not name:
        raise V.SetupError(f'the build under test has no Linux binary for this controller ({machine})')
    return name


class Client:
    def __init__(self, t, account):
        self.t, self.account = t, account
        self.home = Path(tempfile.mkdtemp(prefix='g31-pb-'))
        self.binary = self.home / '.local' / 'bin' / 'pb'
        self.binary.parent.mkdir(parents=True)
        shutil.copy(build.manifest().parent / binary_name(platform.machine()), self.binary)
        self.binary.chmod(0o755)

    def env(self):
        return dict(os.environ, HOME=str(self.home))

    def vault_file(self, password):
        """The vault password for `pb env unlock --password-stdin`, in a 0600 file that close() removes."""
        path = self.home / 'vault-password'
        path.write_text(password)
        path.chmod(0o600)
        return path

    def run(self, *args, timeout=90):
        return subprocess.run([str(self.binary), *args], capture_output=True, text=True, timeout=timeout,
                              env=self.env(), stdin=subprocess.DEVNULL, check=False)

    def sign_in(self):
        """`pb login --no-browser`, approved in the account's browser; then `pb auth status` must name the account."""
        process = subprocess.Popen([str(self.binary), 'login', '--no-browser', '--json'], env=self.env(),
                                   stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
        try:
            url = self._approval_url(process)
            self.account.approve_cli_login(url)
            if process.wait(120) != 0:
                raise V.CheckFailed('pb login on the controller did not finish after the approval')
        finally:
            if process.poll() is None:
                process.kill()
        status = self.run('auth', 'status', '--json')
        answer = json.loads(status.stdout or 'null') if status.returncode == 0 else None
        signed = isinstance(answer, dict) and (answer.get('data') or answer).get('signed_in') is True
        if not signed:
            raise V.CheckFailed('pb auth status on the controller does not say signed in')

    def _approval_url(self, process):
        lines, text = queue.Queue(), ''

        def pump():
            for line in process.stdout:
                lines.put(line)
            lines.put(None)

        threading.Thread(target=pump, daemon=True).start()
        deadline = time.monotonic() + LOGIN_SECONDS
        while True:
            try:
                line = lines.get(timeout=max(deadline - time.monotonic(), 0.1))
            except queue.Empty:
                break
            if line is None:
                break
            text += line
            match = APPROVAL.search(text)
            if match:
                return self.t.secret(json.loads(match.group(1)))
        raise V.SetupError('pb login on the controller printed no approval link')  # the output may hold a token: not printed

    def close(self):
        try:
            if self.binary.exists():
                self.run('logout', '--json')  # best effort: the HOME is removed either way
        finally:
            shutil.rmtree(self.home, ignore_errors=True)
