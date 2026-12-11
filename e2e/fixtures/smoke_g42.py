"""G-42 (accounts): tools/device-smoke fresh_account.mjs and plus_alias_signup.mjs, and the console page checks of
console_pages.py (console/scripts check-layout.mjs, check-answers-readable.mjs, check-requests-menu.mjs), run unchanged on
the cell's browser runner (fixtures/browser.py). Each script is node, run in the runner's drivers directory; that
directory's node_modules links the pinned Playwright, so the scripts' own `import "playwright-core"` resolves.

A page check passes when every line it prints as PASS and none as FAIL (or SKIP). plus_alias_signup.mjs prints one JSON
line of steps and exits 1 when one failed. fresh_account.mjs prints a marker line on success and exits 1 otherwise.
Nothing printed by these scripts is kept unredacted: the harness logs go through t.redact.
"""
import base64
import io
import json
import re
import shlex
import tarfile

from e2e.core import config, verdict as V
from e2e.fixtures import browser, bundlecache

ACCOUNT_SCRIPTS = ('fresh_account.mjs', 'plus_alias_signup.mjs')  # tools/device-smoke
PAGE_CHECKS = ('check-layout.mjs', 'check-answers-readable.mjs', 'check-requests-menu.mjs')  # console/scripts
STEP = re.compile(r'^(PASS|FAIL|SKIP) {2}(.*)$')
ALLOWED_SKIPS = ('offline machine state',)  # as console_rows.py: every other skipped step is a failure
# the Chromium that Playwright installed for this runner (the scripts take its path; the bundled default is not always found)
CHROME = ('export CHROME="$(find "$HOME/.cache/ms-playwright" -path \'*chrome-linux*\' -name chrome -type f 2>/dev/null | sort | tail -1)"; '
          'test -n "$CHROME" || { echo "no Chromium under ms-playwright" >&2; exit 4; }; export PW_CHROMIUM="$CHROME"; ')


def stage(host):
    """Copy the two account scripts and the page checks into the runner's drivers directory (fresh_account.mjs imports
    console_signup.mjs, which the browser runner already stages there)."""
    files = [(name, config.DEVICE_SMOKE / name) for name in ACCOUNT_SCRIPTS] \
        + [(name, config.REPO / 'console' / 'scripts' / name) for name in PAGE_CHECKS]

    def make():
        packed = io.BytesIO()
        with tarfile.open(fileobj=packed, mode='w:gz') as archive:
            for arcname, path in files:
                archive.add(path, arcname=arcname)
        return packed.getvalue()
    link = f'ln -sfn "$HOME/.pbe2e-pw-{browser.PW_VERSION}/node_modules" node_modules'
    host.must(f'cd {shlex.quote(host.root)}/drivers && base64 -d | tar -xzf - && {link}', 'stage the account checks',
              input=base64.b64encode(bundlecache.cached('smoke-g42', files, make)), timeout=120)


def run(host, script, args=(), env=None, timeout=600):
    """(exit code, stdout, stderr) of one script on the runner. ORIGIN and CONSOLE_ORIGIN are the console under test."""
    origin = config.console_origin()
    assigned = {'ORIGIN': origin, 'CONSOLE_ORIGIN': origin, **(env or {})}
    prefix = ''.join(f'{key}={shlex.quote(str(value))} ' for key, value in assigned.items())
    argv = ' '.join(shlex.quote(str(arg)) for arg in args)
    return host.ssh(f'{CHROME}cd {shlex.quote(host.root)}/drivers && {prefix}timeout -k 10 {int(timeout)} node {script} {argv}',
                    timeout=int(timeout) + 45)


def page_failures(label, code, output):
    """What failed in one page check: each FAIL/SKIP line, a nonzero exit, or no PASS line at all. [] when it passed."""
    seen = [found.groups() for found in (STEP.match(line) for line in output.splitlines()) if found]
    failed = [f'{label}: {text}' for state, text in seen if state == 'FAIL' or (state == 'SKIP' and not text.startswith(ALLOWED_SKIPS))]
    passed = sum(1 for state, _ in seen if state == 'PASS')
    if not failed and (code or not passed):
        failed = [f'{label}: exit {code} with {passed} passed steps']
    return failed


def account_steps(output):
    """The steps plus_alias_signup.mjs printed as its JSON line: [(ok, text)]. A missing line is one failed step."""
    for line in reversed(output.splitlines()):
        if line.startswith('{'):
            try:
                steps = json.loads(line).get('steps')
            except ValueError:
                continue
            if isinstance(steps, list):
                return [(bool(s.get('ok')), f"{s.get('step')}: {s.get('detail', '')}") for s in steps]
    return [(False, 'no step list printed')]


def own_directory(host, label):
    """A directory for one throwaway account of this row, on the runner (removed with the browser directory)."""
    return f'{host.root}/accounts/{label}-{host.number()}'


def remove_if_signed_up(host, directory):
    """Cleanup: delete the row's throwaway account if its files are still there (a failed run). A deleted account has none."""
    code, _, _ = host.ssh(f'test -f {shlex.quote(directory)}/account.json', timeout=30)
    if code:
        return
    code, _, _ = host.ssh(f'test -f {shlex.quote(directory)}/state.json', timeout=30)
    if code:  # sign-up died before it saved a session: there is nothing to sign in with, only the files to forget
        host.must(f'rm -f {shlex.quote(directory)}/account.json', 'forget the unfinished account')
        return
    code, out, err = run(host, 'fresh_account.mjs', ('delete', directory), timeout=900)
    if code:
        raise RuntimeError(f'could not delete the throwaway account: {(err or out).strip()[-300:]}')
    host.must(f'rm -f {shlex.quote(directory)}/account.json {shlex.quote(directory)}/state.json', 'forget the deleted account')
