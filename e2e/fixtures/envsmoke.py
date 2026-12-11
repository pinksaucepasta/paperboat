"""The ENV checks of tools/device-smoke, run as they are against a cell's own account and machines.

A check that drives pb on the machine it runs on (env_scopes.py, env_revoke_rotation.py, env_vault_lifecycle.py) is staged
on a Linux device of the cell (the script and the device-smoke modules it imports) and run there. env_team_scopes.py takes
its two pb commands as arguments: it runs on the controller with each command being pb_over_ssh on the owner's and the
member's device. Every one ends with one receipt line, {"check", "status": "PASS", <one boolean per thing proved>}, and
a non-zero exit when something failed: a golden step passes when the exit is 0, the status is PASS and every key the
step names is true. Nothing of the scripts is changed; passwords and recovery codes are 0600 files on the devices."""
import ast
import base64
import io
import json
import os
import shlex
import subprocess
import sys
import tarfile
from types import SimpleNamespace

from e2e.core import config
from e2e.core import verdict as V
from e2e.fixtures import bundlecache

PYTHON = 'python3'


def imported(script):
    """The device-smoke modules `script` imports, itself included, found by reading imports (also the ones inside
    functions) from the files of tools/device-smoke."""
    found, queue = set(), [script]
    while queue:
        name = queue.pop()
        if name in found:
            continue
        found.add(name)
        tree = ast.parse((config.DEVICE_SMOKE / name).read_text())
        for node in ast.walk(tree):
            modules = [alias.name for alias in node.names] if isinstance(node, ast.Import) else \
                [node.module] if isinstance(node, ast.ImportFrom) and node.module and not node.level else []
            for module in modules:
                module = module.split('.')[0] + '.py'
                if (config.DEVICE_SMOKE / module).is_file():
                    queue.append(module)
    return sorted(found)


def bundle(script):
    files = [(name, config.DEVICE_SMOKE / name) for name in imported(script)]

    def make():
        packed = io.BytesIO()
        with tarfile.open(fileobj=packed, mode='w:gz') as archive:
            for arcname, path in files:
                archive.add(path, arcname=arcname)
        return packed.getvalue()
    return bundlecache.cached('smoke-closure', files, make)


def stage(device, script):
    """The script and its modules in a directory of the device's workdir. -> the directory."""
    directory = device.path(device.workdir, 'smoke-' + script.removesuffix('.py'))
    device.sh(f'mkdir -p {shlex.quote(directory)} && cd {shlex.quote(directory)} && base64 -d | tar -xzf -',
              input=base64.b64encode(bundle(script)), timeout=120).ok()
    return directory


def run_staged(device, script, arguments, timeout=900):
    """`python3 script arguments` on the device, in its staged directory; that device is the one under test."""
    directory = stage(device, script)
    words = ' '.join(shlex.quote(str(argument)) for argument in arguments)
    return device.sh(f'cd {shlex.quote(directory)} && PB_SMOKE_ALLOW_REAL_HOME=1 {PYTHON} {script} {words}',
                     timeout=timeout)


def receipt(text):
    """The last JSON line of `text` that has a "check" and a "status", or {} when the script printed none."""
    for line in reversed((text or '').splitlines()):
        line = line.strip()
        if line.startswith('{'):
            try:
                found = json.loads(line)
            except ValueError:
                continue
            if isinstance(found, dict) and 'check' in found and 'status' in found:
                return found
    return {}


def problems(done, keys):
    """What is wrong with one finished smoke check, empty when it passed: the exit, the status, a key that is not true.
    Only names and the script's own detail text are reported; the script prints no value."""
    found, out = receipt(done.stdout), []
    if done.code != 0:
        out.append(f'exit {done.code}')
    if found.get('status') != 'PASS':
        out.append('status ' + (str(found.get('status')) if found else 'none (no receipt line)'))
    if found.get('detail'):
        out.append(f'detail: {found["detail"]}')
    out += [f'{key} is not true' for key in keys if found.get(key) is not True]
    if out:
        out.append('output tail: ' + (done.stderr or done.stdout)[-400:].replace('\n', ' | '))
    return out


def run_team_scopes(team, owner, member, owner_password, member_password, member_account, member_email, timeout=1500):
    """env_team_scopes.py on the controller, owner and member driven over ssh. -> a result with code, stdout, stderr."""
    repo = str(config.REPO)
    command = f'{shlex.quote(sys.executable)} -m e2e.fixtures.pb_over_ssh'
    argv = [sys.executable, str(config.DEVICE_SMOKE / 'env_team_scopes.py'), '--team', team,
            '--owner-cmd', f'{command} {shlex.quote(owner.host.alias)}', '--owner-password-file', owner_password,
            '--member-cmd', f'{command} {shlex.quote(member.host.alias)}', '--member-password-file', member_password,
            '--member-account', member_account, '--member-email', member_email]
    try:
        done = subprocess.run(argv, capture_output=True, text=True, timeout=timeout, cwd=repo, check=False,
                              stdin=subprocess.DEVNULL, env={**os.environ, 'PYTHONPATH': repo})
    except subprocess.TimeoutExpired as error:
        raise V.CheckFailed(f'env_team_scopes.py did not finish within {timeout}s') from error
    return SimpleNamespace(code=done.returncode, stdout=done.stdout, stderr=done.stderr)
