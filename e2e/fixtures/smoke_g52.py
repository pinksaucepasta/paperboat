"""Run the device-smoke workspace, auth, setup and reset checks for G-52 on the cell's own machine and account.

The checks keep their logic (smokerun.stage copies them; smokerun.judge reads their receipts). This module adds what
G-52 needs on top: the environment each check is given (PB_SMOKE_ALLOW_REAL_HOME for the device under test, the
retained team for workspace_lifecycle), a check that waits for a browser approval (auth_lifecycle: pb login), and a
plain run for the reset phases, which print no receipt until the second phase. On Windows the check runs on the
controller and reaches pb.exe over ssh, as smokerun.run does.
"""
import contextlib
import shlex
import shutil
import subprocess
import sys
import tempfile
from pathlib import Path

from e2e.core import config, verdict as V
from e2e.fixtures import smokerun

SCRIPTS = ('workspace_lifecycle', 'auth_lifecycle', 'setup_recovery', 'reset_lifecycle')
# The device under test is this check's own machine, so the checks may run pb's local commands with its real HOME.
ALLOW_REAL_HOME = {'PB_SMOKE_ALLOW_REAL_HOME': '1'}


def make_scratch(device):
    """The check's TMPDIR on the controller, kept for both phases of reset_lifecycle (it keeps its state there between
    them); None for a Unix device, whose TMPDIR is the staged directory's tmp."""
    return tempfile.mkdtemp(prefix='pbe2e-smoke-') if device.is_windows else None


def drop_scratch(scratch):
    if scratch:
        shutil.rmtree(scratch, ignore_errors=True)


def run_script(device, directory, script, args, env, seconds, scratch=None):
    """-> (exit code, output) of one smoke script with `env` added to ALLOW_REAL_HOME. `scratch`: make_scratch's directory."""
    env = {**ALLOW_REAL_HOME, **(env or {})}
    if device.is_windows:
        with contextlib.ExitStack() as stack:
            scratch = scratch or stack.enter_context(tempfile.TemporaryDirectory(prefix='pbe2e-smoke-'))
            done = subprocess.run([sys.executable, str(config.DEVICE_SMOKE / f'{script}.py'), *map(str, args)],
                                  capture_output=True, text=True, timeout=seconds, cwd=config.DEVICE_SMOKE,
                                  env=dict(smokerun.environment(device), **env, TMPDIR=scratch, TEMP=scratch, TMP=scratch),
                                  stdin=subprocess.DEVNULL, check=False)
            output = done.stdout + done.stderr
            for path in sorted(Path(scratch).glob(smokerun.DIAGNOSTIC + '*')):
                output += f'\n--- {path.name}\n' + path.read_text(errors='replace')[:3000]
        return done.returncode, output
    result = device.sh(smokerun.command(directory, script, args), timeout=seconds, env=env)
    return result.code, result.output


def check(device, directory, script, args, name, seconds, env=None, scratch=None):
    """One smoke check that must print its PASS receipt `name`; -> the receipt (CheckFailed otherwise)."""
    return smokerun.judge(*run_script(device, directory, script, args, env, seconds, scratch), name)


def phase(device, directory, script, args, env=None, seconds=600, scratch=None):
    """A smoke phase that prints no receipt (reset_lifecycle reset): -> its output, V.CheckFailed when it exits non-zero."""
    code, output = run_script(device, directory, script, args, env, seconds, scratch)
    if code != 0:
        raise V.CheckFailed(f'{script} {" ".join(args)} exited {code}: {output[-1500:]}')
    return output


class Background:
    """A smoke check started detached (auth_lifecycle waits for a browser approval): its approval link, then its end.

    On Unix the check runs on the device, with its link and exit code in files there; on Windows it runs on the
    controller, as smokerun.run does, with the files on the controller.
    """

    def __init__(self, device, directory, script, target, env, tag):
        self.device, self.directory, self.script = device, directory, script
        self.url = f'{directory}/{tag}.url'
        self.out = f'{directory}/{tag}.out'
        self.rc = f'{directory}/{tag}.rc'
        self.env = {**ALLOW_REAL_HOME, **(env or {})}
        self.target = target
        self.process = None
        if device.is_windows:
            self.scratch = tempfile.mkdtemp(prefix='pbe2e-auth-')
            self.url_path = Path(self.scratch) / 'login-url'
            self.out_path = Path(self.scratch) / 'out'
            self.out_file = open(self.out_path, 'w')
            self.process = subprocess.Popen(
                [sys.executable, str(config.DEVICE_SMOKE / f'{script}.py'), target, str(self.url_path)],
                stdout=self.out_file, stderr=subprocess.STDOUT, cwd=config.DEVICE_SMOKE,
                env=dict(smokerun.environment(device), **self.env), stdin=subprocess.DEVNULL)
        else:
            command = smokerun.command(directory, script, [target, self.url])
            self.pid = f'{directory}/{tag}.pid'
            inner = (f'echo $$ > {shlex.quote(self.pid)}; ({command}) > {shlex.quote(self.out)} 2>&1; '
                     f'echo $? > {shlex.quote(self.rc)}')
            # Its own process group, so discard() stops pb login too (macOS has no setsid command).
            group = 'import os,sys; os.setsid(); os.execvp(sys.argv[1], sys.argv[1:])'
            try:
                # `;`, not `&&`: with && the & backgrounds a shell that keeps ssh open until pb login ends, while the
                # approval it waits for is only given after this call returns
                device.sh(f'cd {shlex.quote(directory)} || exit 1; nohup python3 -c {shlex.quote(group)} '
                          f'sh -c {shlex.quote(inner)} </dev/null >/dev/null 2>&1 &', timeout=180, env=self.env).ok()
            except BaseException:
                self.discard()  # a launch that timed out may still have started pb login, which holds the login lock
                raise

    def approval_link(self):
        """The approval link pb printed, or '' while there is none yet."""
        if self.device.is_windows:
            return self.url_path.read_text().strip() if self.url_path.exists() else ''
        return self.device.sh(f'cat {shlex.quote(self.url)} 2>/dev/null', timeout=30).stdout.strip()

    def ended(self):
        """(exit code, output) once the check has ended, else None."""
        if self.device.is_windows:
            if self.process.poll() is None:
                return None
            return self.process.returncode, self.out_path.read_text(errors='replace')
        code = self.device.sh(f'cat {shlex.quote(self.rc)} 2>/dev/null', timeout=30).stdout.strip()
        if not code:
            return None
        return int(code), self.device.sh(f'cat {shlex.quote(self.out)} 2>/dev/null', timeout=60).output

    def discard(self):
        if self.device.is_windows:
            if self.process.poll() is None:  # an approval that never came: do not leave pb login running
                self.process.kill()
                self.process.wait()
            self.out_file.close()
            shutil.rmtree(self.scratch, ignore_errors=True)
            return
        # An approval that never came: stop the whole group (python, pb login) so no live login keeps the lock.
        pid = shlex.quote(self.pid)
        self.device.sh(f'p=$(cat {pid} 2>/dev/null) && kill -TERM "-$p" 2>/dev/null; rm -f {pid}; true', timeout=30)
