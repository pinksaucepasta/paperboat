"""A pb client on the controller, for the tools/device-smoke checks that run pb locally. The controller gets no install:
the client is a throwaway container with a HOME of its own (a directory the controller shares with it) holding a copy of
the build, which the checks are told to run (PAPERBOAT_SMOKE_PB), signed in to the row's account; close() logs it out and
removes the container and that HOME, with the vault password file in it."""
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
# `pb login` adds the computer it runs on to the account, installing as root when it can, so the client's computer is a
# throwaway container on the controller, never the controller itself. pb runs there as the controller's own user: it
# refuses a HOME another account can change, and this one is shared.
IMAGE = 'ubuntu:24.04'
CERTS = '/etc/ssl/certs/ca-certificates.crt'  # a stock image has none, and pb cannot reach the server without them


def docker(*arguments, timeout=300):
    return subprocess.run(['sudo', '-n', 'docker', *arguments], capture_output=True, text=True, timeout=timeout,
                          check=False, stdin=subprocess.DEVNULL)


def wrapper(container, home, binary, uid, gid):
    """The `pb` the checks run: pb in the container as this user, with this process's PAPERBOAT_* settings."""
    where = f'{shlex.quote(container)}'
    return ('#!/bin/sh\n'
            'flags=\n'
            "for name in $(env | sed -n 's/^\\(PAPERBOAT_[A-Z0-9_]*\\)=.*/\\1/p'); do flags=\"$flags -e $name\"; done\n"
            '[ -t 0 ] && flags="$flags -t"\n'
            f'exec sudo -n --preserve-env docker exec -i --user {uid}:{gid} $flags -e HOME={shlex.quote(str(home))} {where} '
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
        (self.home / 'tmp').mkdir()
        real = self.home / 'build' / 'pb'
        real.parent.mkdir()
        shutil.copy(build.manifest().parent / binary_name(platform.machine()), real)
        real.chmod(0o755)
        self.container = self.home.name.replace('_', '-').lower()
        self.binary.write_text(wrapper(self.container, self.home, real, os.getuid(), os.getgid()))
        self.binary.chmod(0o755)
        started = docker('run', '-d', '--init', '--name', self.container, '--hostname', self.container,
                         '-v', f'{self.home}:{self.home}', '-v', f'{CERTS}:{CERTS}:ro', IMAGE, 'sleep', 'infinity')
        if not started.returncode:  # the image knows no such user, and pb looks its own up
            started = docker('exec', self.container, 'sh', '-c',
                             f'groupadd -o -g {os.getgid()} pbclient && useradd -o -u {os.getuid()} -g {os.getgid()} '
                             f'-d {shlex.quote(str(self.home))} -M -s /bin/sh pbclient')
        if started.returncode:
            self.close()
            raise V.SetupError(f'no container for the pb client on the controller: {started.stderr[-500:]}')

    def env(self):
        # no session bus: the controller user's (locked) desktop keyring would fail every login ("OS credential store
        # unavailable"); without it pb keeps its login in the HOME like on a pool runner
        env = dict(os.environ, HOME=str(self.home), PAPERBOAT_SMOKE_PB=str(self.binary), TMPDIR=str(self.home / 'tmp'))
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
            self.run('logout', '--json')  # best effort: the container and the HOME are removed either way
        finally:
            removed = docker('rm', '-f', self.container)
            shutil.rmtree(self.home, ignore_errors=True)
            if removed.returncode and 'No such container' not in removed.stderr:
                raise AssertionError(f'LEFT BEHIND on the controller: the container {self.container}')
