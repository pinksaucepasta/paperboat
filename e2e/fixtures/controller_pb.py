"""A pb client on the controller, for the tools/device-smoke checks that run pb locally. The controller gets no system-wide
install: the client has a HOME of its own with a copy of the build in it, which the checks are told to run
(PAPERBOAT_SMOKE_PB), signed in to the row's account; close() logs it out and removes that HOME, with the vault password
file in it."""
import json
import os
import platform
import queue
import re
import shlex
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
# pb's system install directory on Linux (cli/internal/hostruntime/service/layout.go). A controller that has a pb of its
# own there is, to the client, a computer set up for someone else, and every sign-in is refused.
INSTALL_ROOT = '/usr/local/libexec/paperboat'


def wrapper(binary, uid, gid):
    """A `pb` that runs `binary` as this user in a private mount namespace without the controller's own install; the
    controller's install and its running daemon are untouched."""
    inside = ('home=$1; shift; mount -t tmpfs tmpfs ' + shlex.quote(os.path.dirname(INSTALL_ROOT)) +
              f' && exec setpriv --reuid={uid} --regid={gid} --init-groups env HOME="$home" "$@"')
    return (f'#!/bin/sh\nexec sudo -n --preserve-env unshare -m sh -c {shlex.quote(inside)} sh "$HOME" '
            f'{shlex.quote(str(binary))} "$@"\n')


def binary_name(machine):
    name = ARCH_BINARY.get(machine)
    if not name:
        raise V.SetupError(f'the build under test has no Linux binary for this controller ({machine})')
    return name


def _errors(text):
    """What pb's JSON error lines say (code, category, message, support reference): the rest of the output may hold a
    token and is not printed."""
    found = []
    for line in text.splitlines():
        try:
            error = json.loads(line).get('error')
        except (ValueError, AttributeError):
            continue
        if isinstance(error, dict):
            found.append(' '.join(f'{key}={str(error[key])[:200]}' for key in ('code', 'category', 'message', 'support_reference')
                                  if key in error))
    return '; '.join(found) or 'no error line'


class Client:
    def __init__(self, t, account):
        self.t, self.account = t, account
        self.home = Path(tempfile.mkdtemp(prefix='g31-pb-'))
        self.binary = self.home / 'bin' / 'pb'
        self.binary.parent.mkdir(parents=True)
        shared = os.path.lexists(INSTALL_ROOT)
        real = self.home / 'build' / 'pb' if shared else self.binary
        real.parent.mkdir(exist_ok=True)
        shutil.copy(build.manifest().parent / binary_name(platform.machine()), real)
        real.chmod(0o755)
        if shared:
            self.binary.write_text(wrapper(real, os.getuid(), os.getgid()))
            self.binary.chmod(0o755)

    def env(self):
        # no session bus: the controller user's (locked) desktop keyring would fail every login ("OS credential store
        # unavailable"); without it pb keeps its login in the HOME like on a pool runner
        env = dict(os.environ, HOME=str(self.home), PAPERBOAT_SMOKE_PB=str(self.binary))
        env.pop('DBUS_SESSION_BUS_ADDRESS', None)
        return env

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
            code = process.wait(120)
            self._pump.join(5)
            if code != 0:
                raise V.CheckFailed(f'pb login on the controller did not finish after the approval (exit {code}): '
                                    f'{_errors("".join(self._output))}')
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
        self._output = []  # everything pb printed, for _errors() when it ends badly

        def pump():
            for line in process.stdout:
                self._output.append(line)
                lines.put(line)
            lines.put(None)

        self._pump = threading.Thread(target=pump, daemon=True)
        self._pump.start()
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
        raise V.SetupError(f'pb login on the controller printed no approval link (exit {process.poll()}): {_errors(text)}')

    def close(self):
        try:
            if self.binary.exists():
                self.run('logout', '--json')  # best effort: the HOME is removed either way
        finally:
            shutil.rmtree(self.home, ignore_errors=True)
