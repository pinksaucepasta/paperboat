"""G-22 wrappers: two existing tools/device-smoke checks, run unchanged on the cell's own machine and browser runner.

config_sync_lifecycle.py runs on the machine (smokerun: one receipt, one step per F11 check). console_github.mjs runs on the
browser runner with the account's signed-in state; it prints one PASS or FAIL line per check and exits 0 or 1."""
import base64
import re
import shlex

from e2e.core import config, verdict as V
from e2e.fixtures.browser import PW_DIR

GITHUB_SMOKE = config.DEVICE_SMOKE / 'console_github.mjs'
GITHUB_SECONDS = 600
LIFECYCLE_SECONDS = 2400
LIFECYCLE_CHECKS = ('F11-01 connect+list local/http/ssh', 'F11-01 credentials set/remove (http)',
                    'F11-01 ssh repository validates with a key profile',
                    'F11-02 assign/apply/sync both ways (local repository)',
                    'F11-02 assign/apply/sync both ways (http repository + credentials)',
                    'F11-03 review required then approve', 'F11-03 conflict: list/show/resolve --keep repository',
                    'F11-03 conflict: list/show/resolve --keep machine', 'F11-04 force pull', 'F11-04 force push',
                    'F11-04 unassign', 'F11-04 team default refusal for a custom repository')
LINE = re.compile(r'^(PASS|FAIL)  (.+?)(?:  \((.*)\))?$')


def github_command(root, origin, state):
    """The smoke with its environment, run from the runner's drivers folder; PW_DIR is the pinned Playwright."""
    return (f'cd {shlex.quote(root)}/drivers && ORIGIN={shlex.quote(origin)} STATE={shlex.quote(state)} '
            f'PW_MODULE="{PW_DIR}/node_modules/playwright/index.mjs" exec timeout -k 10 {GITHUB_SECONDS} '
            'node console_github.mjs')


def github_checks(code, output):
    """-> [(passed, step, detail)] from the smoke's PASS/FAIL lines. Exit 0 or 1 is its own verdict; any other exit, or no
    line at all, means the smoke did not run to its end (SetupError)."""
    found = []
    for line in output.splitlines():
        match = LINE.match(line.strip())
        if match:
            found.append((match.group(1) == 'PASS', match.group(2), match.group(3) or ''))
    if code not in (0, 1) or not found:
        raise V.SetupError(f'console_github.mjs did not run to its end (exit {code}, {len(found)} checks printed)')
    return found


def github_connect(t, session):
    """The console GitHub connect check for the account behind `session`. -> github_checks()."""
    host = session.runner
    host.must(f'base64 -d > {shlex.quote(host.root)}/drivers/console_github.mjs', 'stage the GitHub connect check',
              input=base64.b64encode(GITHUB_SMOKE.read_bytes()), timeout=60)
    code, out, err = host.ssh(github_command(host.root, config.console_origin(), session.state_path),
                              timeout=GITHUB_SECONDS + 60)
    if err.strip():
        t.log(f'console_github.mjs stderr:\n{t.redact(err.strip()[-1500:])}')
    return github_checks(code, out)
