"""Run the existing tools/device-smoke checks unchanged, against this cell's own account and hosts, and read their result.

Two kinds of check exist there:
- Python checks (session_lifecycle.py, session_sharing_lifecycle.py, ssh_doctor_lifecycle.py) run ON a signed-in device with
  `python3 <script> <target machine>`; they print one JSON receipt {"check", "status", ...} as the last line. The device gets
  the smoke tree (stage_fixtures.py) in a private directory and its own `pb` is the one under test.
- Shell checks (ssh_*.sh HOST BINARY) run on the controller: they ssh to HOST (a Linux host whose pb is signed in to the
  account), start two throwaway containers there and print one JSON line {"check", "status", "detail"}. Their last step
  revokes machines with cleanup_test_account.py, which edits the shared test account in the production database; a
  throwaway account is deleted by the cell, so the copy of the scripts the cell runs gets a no-op in its place.
"""
import base64
import json
import os
from pathlib import Path
import re
import shlex
import shutil
import subprocess
import sys
import tempfile

from e2e.core import config, verdict as V
from e2e.fixtures import bundlecache

SHELL_FILES = ('ct_env.sh', 'stage_binary.sh')
NOOP_CLEANUP = '#!/usr/bin/env python3\n# the cell deletes its throwaway account, and with it these machines\nraise SystemExit(0)\n'
IMAGE = 'test-systemd'
LISTED = re.compile(r'(ok|fail):\[([^\]]*)\]')


def receipt(output):
    """The last JSON object the check printed that names a check and a status; None when there is none."""
    for line in reversed(output.strip().splitlines()):
        try:
            found = json.loads(line)
        except ValueError:
            continue
        if isinstance(found, dict) and 'check' in found and 'status' in found:
            return found
    return None


def listed(detail):
    """`RESULT ok:[a b ] fail:[c(why) ]` -> (names that passed, text of the failures)."""
    found = dict(LISTED.findall(detail or ''))
    return found.get('ok', '').split(), found.get('fail', '').strip()


def packed_fixtures():
    """stage_fixtures.py's tar.gz of the smoke tree, made once per distinct content on this controller."""
    files = [(path.name, path) for path in sorted(config.DEVICE_SMOKE.glob('*.py'))
             if not path.name.startswith('test_')]

    def make():
        done = subprocess.run([sys.executable, str(config.DEVICE_SMOKE / 'stage_fixtures.py'), str(config.DEVICE_SMOKE)],
                              capture_output=True, timeout=300, stdin=subprocess.DEVNULL, check=False)
        if done.returncode or not done.stdout:
            raise V.SetupError(f'stage_fixtures.py failed: {done.stderr.decode(errors="replace")[-500:]}')
        return done.stdout
    return bundlecache.cached('stage-fixtures', files, make)


def fixtures_archive():
    """The tar.gz the device-smoke runner stages on a device (packed once, then reused by every cell)."""
    return packed_fixtures()


def stage(t, device):
    """The smoke tree in a private directory on `device`; removed in cleanup. -> its path."""
    directory = f'{device.workdir}/smoke-{t.unique("s")}'
    device.sh(f'umask 077; mkdir -p {shlex.quote(directory)} && base64 -d | tar -xzf - -C {shlex.quote(directory)}',
              input=base64.b64encode(fixtures_archive()), timeout=300).ok()
    t.cleanup(lambda: device.sh(f'rm -rf -- {shlex.quote(directory)}', timeout=60), 'the staged smoke tree')
    return directory


def run_python(device, directory, script, args, env=None, timeout=900):
    """One Python smoke check on the device, as the smoke runner calls it. -> (receipt or None, the Result)."""
    settings = {'PB_SMOKE_ALLOW_REAL_HOME': '1', **(env or {})}
    prefix = ' '.join(f'{key}={shlex.quote(str(value))}' for key, value in settings.items())
    command = f'cd {shlex.quote(directory)} && {prefix} python3 {shlex.quote(script)} ' + ' '.join(map(shlex.quote, args))
    result = device.sh(command, timeout=timeout)
    return receipt(result.stdout), result


def ensure_image(t, host):
    """The container image the shell checks start machines from (tools/device-smoke/test-systemd.Dockerfile), built once.
    Cleanup removes the checks' leftover containers and staged builds, and the image only when this call built it."""
    docker = os.environ.get('SMOKE_CT_DOCKER', 'sudo -n docker')
    dockerfile = (config.DEVICE_SMOKE / 'test-systemd.Dockerfile').read_bytes()
    answer = host.run(f'{docker} image inspect {IMAGE} >/dev/null 2>&1 && echo PRESENT || '
                      f'{{ {docker} build -q -t {IMAGE} - >/dev/null && echo BUILT; }}', input=dockerfile, timeout=900).ok()
    built = 'BUILT' in answer.stdout
    if built:  # registered first: cleanups run last-in first-out, so the containers go before their image
        t.cleanup(lambda: host.run(f'{docker} rmi {IMAGE}', timeout=120), f'the {IMAGE} image this cell built')
    # a check that timed out never reached its own finish(): its containers and staged build stay on the host
    t.cleanup(lambda: host.run(f'ids=$({docker} ps -aq --filter name=test-s); [ -z "$ids" ] || {docker} rm -f $ids; '
                               'rm -f /tmp/test-s*-pb /tmp/.pb-stage-*', timeout=300),
              'the ssh checks\' containers and staged builds')
    return built


def run_shell(script, alias, binary, extra=(), timeout=1500):
    """One ssh_*.sh check, unchanged, in a private copy of the scripts. -> (receipt or None, its output)."""
    with tempfile.TemporaryDirectory(prefix='pbe2e-smoke-') as directory:
        for name in (script, *SHELL_FILES):
            shutil.copy(config.DEVICE_SMOKE / name, Path(directory) / name)
        (Path(directory) / 'cleanup_test_account.py').write_text(NOOP_CLEANUP)
        done = subprocess.run(['bash', str(Path(directory) / script), alias, str(binary), *extra], capture_output=True, text=True,
                              timeout=timeout, stdin=subprocess.DEVNULL, check=False, cwd=directory)
    output = done.stdout + done.stderr
    return receipt(output), output


def judge(t, found, output, expected=()):
    """Every check of the script passed: its receipt says PASS and, for the ones that list their parts, each part is there."""
    t.check(found is not None, f'the check printed no result: {output[-700:]}')
    detail = str(found.get('detail', ''))
    t.check(found['status'] == 'PASS', f'{found["check"]} {found["status"]}: {detail[-900:]}')
    passed, failed = listed(detail)
    missing = [name for name in expected if name not in passed]
    t.check(not missing and not failed, f'{found["check"]}: not passed {missing}; {failed}')
