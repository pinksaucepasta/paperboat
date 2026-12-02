"""G-34's recipe checks: tools/device-smoke/recipe_checks.py run unchanged on the controller against the build under test.

The checks make their own throwaway console account and their own machines (fixture containers on SMOKE_FIXTURE_HOST and the
real runners named by SMOKE_RECIPE_LINUX_SSH), and remove them again, so they never touch the cell's account or machines. The
only input the row gives is the build: SMOKE_FIXTURE_PB is the linux/amd64 binary of the manifest under test. Each check passes
when its own receipt line {"check": ..., "status": "PASS"} is printed; anything else fails that check's step.
"""
import json
import os
import subprocess
import sys
from pathlib import Path

from e2e.core import config, verdict as V
from e2e.fixtures import build

# the container checks only: recipe-install:linux (a real runner, installed and uninstalled) does not fit the cell's
# 3600 s bound next to G-34's own steps, so it is not wrapped here. The destructive check comes last.
RECIPE_CHECKS = ('recipe-lifecycle', 'recipe-apply:container', 'recipe-install:container')
SECONDS = 1800  # all three checks, on the fixture host


def receipts(output):
    """{check: receipt} for every JSON line that names its check; the last one wins."""
    found = {}
    for line in output.splitlines():
        line = line.strip()
        if not (line.startswith('{') and line.endswith('}')):
            continue
        try:
            value = json.loads(line)
        except ValueError:
            continue
        if isinstance(value, dict) and 'check' in value:
            found[value['check']] = value
    return found


def outcome(found, check):
    """The receipt of a passing check; CheckFailed when it is missing or not PASS."""
    receipt = found.get(check)
    if receipt is None:
        raise V.CheckFailed(f'{check}: the smoke printed no receipt')
    if receipt.get('status') != 'PASS':
        raise V.CheckFailed(f'{check} {receipt.get("status")}: {receipt.get("detail")}')
    return receipt


def environment():
    """The environment of the smoke run: the build under test is its pb (SMOKE_FIXTURE_PB)."""
    binary = Path(build.manifest()).parent / 'pb-linux-amd64'
    if not binary.is_file():
        raise V.SetupError(f'the build under test has no linux/amd64 pb at {binary}')
    return dict(os.environ, SMOKE_FIXTURE_PB=str(binary))


def run(t, ids=RECIPE_CHECKS):
    """Runs the checks in one smoke process -> (exit code, {check: receipt}, the end of the output, redacted)."""
    try:
        done = subprocess.run([sys.executable, str(config.DEVICE_SMOKE / 'recipe_checks.py'), ','.join(ids)],
                              capture_output=True, text=True, timeout=SECONDS, cwd=config.DEVICE_SMOKE,
                              env=environment(), stdin=subprocess.DEVNULL, check=False)
    except subprocess.TimeoutExpired:
        raise V.SetupError(f'recipe_checks.py ran over {SECONDS} s') from None
    output = done.stdout + done.stderr
    return done.returncode, receipts(done.stdout), t.redact(output[-2000:])
