"""Run an existing tools/device-smoke check as one golden step, against the cell's own account and machines.

The smoke checks keep their logic: they drive the pb that is installed where they run, so on Linux and macOS the files
they import are copied to the client machine and run there with its python3; on Windows they run on the controller and
reach pb.exe over ssh exactly as the smoke suite does (PB_SMOKE_WINDOWS_PB, see tools/device-smoke/winhost.py). A check
passes when it exits 0 and prints its own receipt line {"check": ..., "status": "PASS"}; anything else fails the step with
the end of its output and the check's own failure files (paperboat-f1-error-*, kept in a scratch TMPDIR that goes with the cell).
"""
import ast
import base64
import contextlib
import io
import json
import os
from pathlib import Path
import shlex
import subprocess
import sys
import tarfile
import tempfile

from e2e.core import config, platforms as P, verdict as V
from e2e.fixtures import bundlecache

APT_PYTHON = ('command -v python3 >/dev/null || { export DEBIAN_FRONTEND=noninteractive; apt-get -qq update && '
              'apt-get -qq install -y --no-install-recommends python3 >/dev/null; }')
PYTHON_PACKAGES = {P.DEBIAN: APT_PYTHON, P.UBUNTU: APT_PYTHON,
                   P.ALPINE: 'command -v python3 >/dev/null || apk add --no-progress -q python3'}
DIAGNOSTIC = 'paperboat-f1-error-'  # the smoke's owner-only failure files (pairing_lifecycle.command_diagnostic)


def closure(*scripts):
    """The device-smoke files `scripts` import, transitively, by file name (no extension)."""
    present = {path.stem for path in config.DEVICE_SMOKE.glob('*.py')}
    seen, todo = set(), list(scripts)
    while todo:
        name = todo.pop()
        if name in seen:
            continue
        if name not in present:
            raise V.SetupError(f'no tools/device-smoke/{name}.py')
        seen.add(name)
        tree = ast.parse((config.DEVICE_SMOKE / f'{name}.py').read_text())
        for node in ast.walk(tree):
            if isinstance(node, ast.Import):
                todo += [alias.name.split('.')[0] for alias in node.names if alias.name.split('.')[0] in present]
            elif isinstance(node, ast.ImportFrom) and not node.level and node.module and node.module.split('.')[0] in present:
                todo.append(node.module.split('.')[0])
    return sorted(seen)


def stage(device, *scripts):
    """Copy the checks and what they import to `device` (a Linux or macOS machine); the directory, or '' on Windows."""
    if device.is_windows:
        return ''
    files = [(f'{name}.py', config.DEVICE_SMOKE / f'{name}.py') for name in closure(*scripts)]

    def make():
        packed = io.BytesIO()
        with tarfile.open(fileobj=packed, mode='w:gz') as archive:
            for arcname, path in files:
                archive.add(path, arcname=arcname)
        return packed.getvalue()
    directory = f'{device.workdir}/smoke'  # an f-string: this runs in setup, which must survive fake devices
    device.sh(f'mkdir -p {shlex.quote(directory)} && base64 -d | tar -xzf - -C {shlex.quote(directory)}',
              input=base64.b64encode(bundlecache.cached('smoke-closure', files, make)), timeout=180).ok()
    if getattr(device, 'os', '') == 'container':  # a stock image has no python3; the smoke checks need it as on a host
        device.sh(PYTHON_PACKAGES[device.platform], timeout=600).ok()
        device.sh(f'chmod -R a+rX {shlex.quote(directory)} && chmod 777 {shlex.quote(directory)}', timeout=60).ok()  # the enrolled user runs them
    device.sh('python3 -c "import sys; assert sys.version_info >= (3, 8)" || { echo "no usable python3 for the smoke checks" >&2; exit 1; }',
              timeout=60).ok()
    return directory


def receipt(output, check):
    """The smoke check's own receipt: the last output line that is JSON naming `check`. None when there is none."""
    for line in reversed(output.splitlines()):
        line = line.strip()
        if line.startswith('{') and line.endswith('}'):
            try:
                found = json.loads(line)
            except ValueError:
                continue
            if isinstance(found, dict) and found.get('check') == check:
                return found
    return None


def judge(code, output, check):
    """-> the receipt of a passing check; CheckFailed otherwise."""
    found = receipt(output, check)
    if code != 0 or not found or found.get('status') != 'PASS':
        raise V.CheckFailed(f'{check} did not pass (exit {code}, '
                            f'receipt {json.dumps(found) if found else "none"}): {output[-1500:]}')
    return found


def command(directory, script, args):
    """The check, with its own TMPDIR inside the cell's workdir (removed with it); its private diagnostics are printed after it."""
    run = f'python3 {shlex.quote(script + ".py")}' + ''.join(' ' + shlex.quote(str(arg)) for arg in args)
    return (f'cd {shlex.quote(directory)} && mkdir -p tmp && TMPDIR="$PWD/tmp"; export TMPDIR; {run}; code=$?; '
            f'for f in tmp/{DIAGNOSTIC}*; do [ -f "$f" ] && {{ echo "--- $f"; head -c 3000 "$f"; echo; }}; done; exit $code')


def environment(device):
    """What the smoke needs to find pb.exe on a Windows device (g06's way); nothing for a Unix machine."""
    return dict(os.environ, SMOKE_WINDOWS_SSH=device.host.alias, SMOKE_WINDOWS_PASSWORD='',
                PB_SMOKE_WINDOWS_PB=device.exe())


def run(t, device, directory, script, args, check, seconds):
    """One smoke check on `device` (staged into `directory` by stage()). -> its receipt; CheckFailed when it did not pass."""
    if device.is_windows:
        with tempfile.TemporaryDirectory(prefix='pbe2e-smoke-') as scratch:  # the check's diagnostics land here, not in /tmp
            done = subprocess.run([sys.executable, str(config.DEVICE_SMOKE / f'{script}.py'), *map(str, args)],
                                  capture_output=True, text=True, timeout=seconds, cwd=config.DEVICE_SMOKE,
                                  env=dict(environment(device), TMPDIR=scratch, TEMP=scratch, TMP=scratch),
                                  stdin=subprocess.DEVNULL, check=False)
            code, output = done.returncode, done.stdout + done.stderr
            for path in sorted(Path(scratch).glob(DIAGNOSTIC + '*')):
                output += f'\n--- {path.name}\n' + path.read_text(errors='replace')[:3000]
        t.log(f'{script} exit={code}\n{output[-2500:]}')
    else:
        with getattr(device, 'enrolled', contextlib.nullcontext)():  # a Modal sandbox: the service user, as pb's own commands
            result = device.sh(command(directory, script, args), timeout=seconds)
        code, output = result.code, result.output
    return judge(code, output, check)
