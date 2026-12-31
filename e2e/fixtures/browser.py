"""t.browser(): Playwright drivers (suites/golden/browser/*.mjs) on a claimed Linux pool runner, never on the
controller.

One runner per cell, claimed through fixtures/devices.py, holds everything the cell's browsers and accounts need
in one private directory that cleanup removes. Secrets travel on stdin and live only in 0600 files there. The
transport here is a quiet ssh: a driver's answer can carry a token or an address, so it is never written to the
transcript; only the driver's step lines (scrubbed on the runner) and its verdict are.

A driver ends exactly one of three ways: a result, a failed assertion (CheckFailed) or harness trouble
(SetupError). Screenshots and a sanitised HAR are always written on the runner and pulled into the cell's
evidence when the cell does not pass.

Before a cell gets a browser, the commit the served console was built from (the sentry release its own pages
carry) is noted as console_sha beside build_sha. A console older than the build under test, unknown or unreadable
is SETUP-FAIL for every cell that gets a browser, whether it tests the console or only signs up or approves a sign-in
through it: an unverified console is no pass. Only a browser from host_for() reaches the console, so no row has to
declare that it does (check_console).
"""
import base64
import http.client
import io
import itertools
import json
import os
from pathlib import Path
import re
import shlex
import subprocess
import tarfile
import threading
import time
import urllib.request

from e2e.core import config, verdict as V
from e2e.core.context import SUPPORT_REF
from e2e.fixtures import build, bundlecache
from e2e.platforms import ssh as sshrun

# pinned: the drivers and both browser engines come from exactly this release
PW_VERSION = '1.65.1'
PW_DIR = f'$HOME/.pbe2e-pw-{PW_VERSION}'
ENGINES = ('chromium', 'webkit', 'firefox')

DRIVERS = config.REPO / 'e2e' / 'suites' / 'golden' / 'browser'
# the proven mail inbox / hosted sign-up and Stripe test Checkout helpers, staged beside the drivers
SHARED = ('console_signup.mjs', 'stripe_pay.mjs')

SSH = ['ssh', '-o', 'BatchMode=yes', '-o', 'ConnectTimeout=20', '-o', 'ServerAliveInterval=15',
       '-o', 'ServerAliveCountMax=4']

_HOSTS_LOCK = threading.Lock()

# a public page of the console that carries the commit it was built from (next.config.ts bakes it into the build)
CONSOLE_RELEASE_PAGE = '/auth/failed'
CONSOLE_RELEASE = re.compile(r'sentry-release=([0-9a-f]{40})(?![0-9a-f])')
# everything the console is built from: its own tree, the API description it checks against, and its two WASM
# programs with every package of this repository they import (the selftests prove this list covers the imports)
CONSOLE_INPUTS = (
    'console', 'server/docs/openapi.json', 'cli/go.mod', 'cli/go.sum', 'shared/go.mod', 'shared/go.sum',
    'cli/cmd/browserterminal-wasm', 'cli/cmd/environmentvault-wasm', 'cli/internal/environmente2ee',
    'cli/internal/browserterminal', 'cli/internal/dotenv', 'cli/internal/hostruntime/browserbroadcast', 'cli/internal/hostruntime/protocol', 'cli/internal/recording',
    'cli/internal/storedmanifest', 'cli/internal/transfername',
    'shared/addrlimit', 'shared/base64url', 'shared/capver', 'shared/carriertunnel', 'shared/clientcaps',
    'shared/clockleeway', 'shared/configsync',
    'shared/connectorprotocol', 'shared/diagnosticlog', 'shared/dnscap', 'shared/envname', 'shared/httptransport', 'shared/hybridkem',
    'shared/jsonfile', 'shared/lanaddr', 'shared/lazyre', 'shared/machinechannel', 'shared/machineservices', 'shared/nodemesh', 'shared/paging',
    'shared/peernetwork', 'shared/peertransport/endpointidentity', 'shared/policy', 'shared/recipe', 'shared/recording',
    'shared/relaylimits', 'shared/safego', 'shared/schemagen', 'shared/serverclock', 'shared/storedfiles', 'shared/supportref',
    'shared/strictjson', 'shared/teambucket', 'shared/terminaldetails',
    'shared/terminalend', 'shared/terminalprotocol', 'shared/vaultprotocol')


def deployed_console_sha():
    """The commit the console served right now was built from."""
    request = urllib.request.Request(config.console_origin() + CONSOLE_RELEASE_PAGE,
                                     headers={'User-Agent': 'pb-e2e', 'Cache-Control': 'no-cache'})
    try:
        with urllib.request.urlopen(request, timeout=30) as answer:
            page = answer.read(4_000_000).decode('utf-8', 'replace')
    except (OSError, http.client.HTTPException) as problem:
        raise V.SetupError(f'cannot read the served console to learn its build: {type(problem).__name__}') from None
    found = set(CONSOLE_RELEASE.findall(page))
    if len(found) != 1:
        raise V.SetupError(f'the served console does not say which commit it was built from: {len(found)} releases '
                           f'in {CONSOLE_RELEASE_PAGE}')
    return found.pop()


def check_console(t):
    """Note console_sha and build_sha, and refuse the cell a served console that is not verified: older than the build
    under test, unknown or unreadable."""
    built = build.info()['commit']
    t.note('build_sha', built)
    try:
        require_fresh_console(t, built)
    except V.SetupError as problem:
        # A run that is not final, during a roll: E2E_CONSOLE_SKEW=record runs the row anyway, and its result and the
        # run's report say that the console was unverified.
        if os.environ.get('E2E_CONSOLE_SKEW') != 'record':
            raise
        t.note('console_skew', str(problem))


def require_fresh_console(t, built):
    """The served console is built from `built` or a later commit, or from one whose console inputs are the same."""
    t.note('console_sha', 'unknown')
    deployed = deployed_console_sha()
    t.note('console_sha', deployed)
    if deployed == built:
        return deployed
    known = lambda: build.git('cat-file', '-e', f'{deployed}^{{commit}}', check=False).returncode == 0
    if not known():
        build.git('fetch', '--quiet', 'origin', 'main', check=False)
        if not known():
            raise V.SetupError(f'the served console is built from {deployed[:12]}, a commit origin/main does not have')
    newer = build.git('merge-base', '--is-ancestor', built, deployed, check=False).returncode
    if newer == 0:
        return deployed
    differs = build.git('diff', '--quiet', deployed, built, '--', *CONSOLE_INPUTS,
                        ':(exclude,glob)**/*_test.go', check=False).returncode
    if newer == 1 and differs == 0:
        return deployed
    if newer == 1 and differs == 1:
        raise V.SetupError(f'stale console: it serves {deployed[:12]}, the build under test is {built[:12]} and the '
                           'console was changed in between')
    raise V.SetupError(f'cannot compare the served console {deployed[:12]} with the build {built[:12]} '
                       f'(git exit {newer}/{differs})')


def ssh_alias(device):
    """The ssh alias of a linux Device."""
    for value in (getattr(device, 'ssh_alias', None), getattr(getattr(device, 'host', None), 'alias', None),
                  getattr(device, 'alias', None), getattr(device, 'label', None)):
        if isinstance(value, str) and re.fullmatch(r'[A-Za-z0-9._-]+', value):
            return value
    raise V.SetupError(f'the browser device {device!r} has no ssh alias')


def install_engine(t, alias, engine):
    """The pinned Playwright and `engine` with its system libraries on the runner `alias`, once per runner (a flock'd marker)."""
    t.log(f'browser:{alias} preparing playwright {PW_VERSION} {engine}')
    script = (f'set -e; command -v node >/dev/null || {{ echo "node is not installed on this runner" >&2; exit 3; }}; d="{PW_DIR}"; mkdir -p "$d"; cd "$d"; exec 9>lock; flock -w 900 9; '
              f'if [ ! -f ok-{engine} ]; then '
              f'[ -f node_modules/playwright/package.json ] || npm install --silent --no-audit --no-fund playwright@{PW_VERSION} >npm.log 2>&1 || {{ tail -5 npm.log >&2; exit 4; }}; '
              f'npx playwright install --with-deps {engine} >install-{engine}.log 2>&1 || {{ tail -15 install-{engine}.log >&2; exit 5; }}; '
              f'touch ok-{engine}; fi')
    code, out, err = sshrun.run_argv([*SSH, *sshrun.control_options(alias), alias, 'bash -lc ' + shlex.quote(script)], None, 1200)
    if code:
        raise V.SetupError(f'browser runner {alias}: install playwright {engine} failed (exit {code}): '
                           f'{t.redact((err.decode(errors="replace") or out.decode(errors="replace")).strip()[-400:])}')


class BrowserHost:
    """The cell's browser runner: one private directory, the drivers, the pinned Playwright."""

    def __init__(self, t, device):
        self.t, self.device = t, device
        self.alias = ssh_alias(device)
        self.root = ''
        self._home = ''
        self.keep = ''  # why the directory must stay (an account in it could not be deleted)
        self._engines = set()
        self._numbers = itertools.count(1)
        self._lock = threading.Lock()

    # ---- the quiet transport
    def ssh(self, script, input=None, timeout=60):
        """(code, stdout, stderr) of a bash script on the runner. Nothing of it is logged here."""
        argv = [*SSH, *sshrun.control_options(self.alias), self.alias, 'bash -lc ' + shlex.quote(script)]
        data = input.encode() if isinstance(input, str) else input
        code, out, err = sshrun.run_argv(argv, data, timeout)
        return code, out.decode(errors='replace'), err.decode(errors='replace')

    def must(self, script, what, input=None, timeout=60):
        code, out, err = self.ssh(script, input=input, timeout=timeout)
        if code:
            raise V.SetupError(f'browser runner {self.alias}: {what} failed (exit {code}): '
                               f'{self.t.redact((err or out).strip()[-400:])}')
        return out

    def number(self):
        return next(self._numbers)

    def prepare(self):
        run = re.sub(r'[^A-Za-z0-9-]', '-', f'{self.t.run_id}-{self.t.test.id}-{self.t.platform}-{self.t.copy}')
        name = f'{run}-{self.t.tag}'
        self.root = self.must(f'umask 077; d="$HOME/.pbe2e-golden/{name}"; mkdir -p "$d/drivers" "$d/out" "$d/s" "$d/accounts"'
                              ' && chmod 700 "$HOME/.pbe2e-golden" "$d" && printf %s "$d"',
                              'make the private directory').strip()
        if not re.fullmatch(r'/[A-Za-z0-9._/-]+', self.root) or not self.root.endswith(name):
            raise V.SetupError(f'browser runner {self.alias}: unusable directory {self.root!r}')
        self.t.cleanup(self._remove, f'the browser directory on {self.alias}')
        self.t.collector('browser screenshots, console and HAR', self.pull)
        self.stage()
        self.engine('chromium')
        self.t.note('browser_host', self.alias)
        self.t.note('playwright', PW_VERSION)

    def stage(self):
        files = [(path.name, path) for path in sorted(DRIVERS.glob('*.mjs'))] \
            + [(name, config.DEVICE_SMOKE / name) for name in SHARED]

        def make():
            packed = io.BytesIO()
            with tarfile.open(fileobj=packed, mode='w:gz') as archive:
                for arcname, path in files:
                    archive.add(path, arcname=arcname)
            return packed.getvalue()
        self.must(f'cd {shlex.quote(self.root)}/drivers && base64 -d | tar -xzf -', 'stage the drivers',
                  input=base64.b64encode(bundlecache.cached('browser-drivers', files, make)), timeout=120)

    def engine(self, engine):
        """The pinned Playwright and this engine with its system libraries, installed once per runner."""
        if engine not in ENGINES:
            raise V.SetupError(f'unknown browser engine {engine!r}')
        with self._lock:
            if engine in self._engines:
                return
            install_engine(self.t, self.alias, engine)
            self._engines.add(engine)

    # ---- one driver
    def node(self, script, args=None, env=None, state=None, out=None, timeout=300):
        """Run drivers/<script>.mjs. -> its result dict; CheckFailed or SetupError otherwise."""
        if not re.fullmatch(r'[a-z0-9_]+', script) or not (DRIVERS / f'{script}.mjs').is_file():
            raise V.SetupError(f'no browser driver suites/golden/browser/{script}.mjs')
        mail = config.mail()
        for key in ('E2E_MAIL_USER', 'E2E_MAIL_PASSWORD'):
            if key in mail:
                self.t.secret(mail[key])
        env = {str(key): str(value) for key, value in {**mail, **(env or {})}.items()}
        self.engine(env.get('E2E_ENGINE', 'chromium'))
        out = out or f'{self.root}/out/{script}-{self.number()}'
        if not self._home:
            self._home = self.must('printf %s "$HOME"', 'read HOME').strip()
        payload = {'origin': config.console_origin(), 'args': args or {}, 'env': env, 'state': state, 'out': out,
                   'pw': f'{self._home}/.pbe2e-pw-{PW_VERSION}/node_modules/playwright/index.mjs',
                   'deadline': max(20, int(timeout) - 20)}
        started = time.monotonic()
        code, stdout, stderr = self.ssh(
            f'cd {shlex.quote(self.root)}/drivers && exec timeout -k 10 {int(timeout)} node {script}.mjs',
            input=json.dumps(payload), timeout=int(timeout) + 45)
        return self.verdict(script, code, stdout, stderr, time.monotonic() - started)

    def verdict(self, script, code, stdout, stderr, seconds):
        marker, body = '', None
        for line in reversed(stdout.splitlines()):
            match = re.match(r'(E2E-RESULT|E2E-FAIL|E2E-SETUP) (.*)$', line)
            if match:
                marker = match.group(1)
                try:
                    body = json.loads(match.group(2))
                except ValueError:
                    marker = ''
                break
        message = (body or {}).get('message', '') if marker != 'E2E-RESULT' else ''
        self.t.log(f'browser:{self.alias} {script}.mjs exit={code} {seconds:.1f}s {marker or "no verdict"}'
                   + (f'\n  {stderr.strip()[-3000:]}' if stderr.strip() else '')
                   + (f'\n  {message}' if message else ''))
        extras = ''
        if marker == 'E2E-FAIL':
            errors = [f'{e.get("status")} {e.get("method")} {e.get("url")} {e.get("reference", "")}'
                      for e in body.get('serverErrors', [])]
            thrown = [f'{e.get("url")}: {e.get("error")}' for e in body.get('pageErrors', [])]
            logged = [f'{e.get("type")} {e.get("text")}' for e in body.get('consoleErrors', [])]
            extras = ((' | server errors: ' + '; '.join(errors[:5])) if errors else '') + (
                (' | page errors: ' + '; '.join(thrown[:3])) if thrown else '') + (
                (' | console: ' + '; '.join(logged[-3:])) if logged else '')
        for reference in SUPPORT_REF.findall(message + extras + stderr):
            if reference not in self.t.support_refs:
                self.t.support_refs.append(reference)
        if code == 0 and marker == 'E2E-RESULT' and isinstance(body, dict):
            return body
        if code == 10 and marker == 'E2E-FAIL':
            raise V.CheckFailed(self.t.redact(f'{script}: {message}{extras}'))
        if code == 11 and marker == 'E2E-SETUP':
            raise V.SetupError(self.t.redact(f'{script}: {message}'))
        if code in (124, 137):
            raise V.CheckFailed(f'{script}: the browser step did not finish and was killed (exit {code})')
        raise V.SetupError(self.t.redact(f'{script}: the driver ended with exit {code} and no verdict: '
                                         f'{(stderr or stdout).strip()[-500:]}'))

    # ---- evidence and cleanup
    def pull(self, directory):
        """Screenshots, the page console and sanitised HARs. A raw HAR never leaves the runner."""
        code, out, err = self.ssh(f'cd {shlex.quote(self.root)} && tar --exclude="*.raw" --exclude="*.tmp-*" -czf - out | base64',
                                  timeout=240)
        if code:
            raise RuntimeError(f'could not pull browser evidence from {self.alias}: {err.strip()[-200:]}')
        target = Path(directory) / 'browser'
        target.mkdir(parents=True, exist_ok=True)
        with tarfile.open(fileobj=io.BytesIO(base64.b64decode(out)), mode='r:gz') as archive:
            archive.extractall(target, filter='data')

    def _remove(self):
        if self.keep:
            raise RuntimeError(f'kept {self.root} on {self.alias}: {self.keep}')
        code, _, err = self.ssh(f'rm -rf -- {shlex.quote(self.root)} && test ! -e {shlex.quote(self.root)}', timeout=60)
        if code:
            raise RuntimeError(f'could not remove {self.root} on {self.alias}: {err.strip()[-200:]}')


def chromium_on(host):
    """The pinned Playwright's Chromium on the cell's browser runner (for remote_chrome.sh: a controller-side Playwright
    script whose browser runs there)."""
    path = host.must('ls -d "$HOME"/.cache/ms-playwright/chromium-*/chrome-linux*/chrome 2>/dev/null | sort -V | tail -1',
                     'find the browser runner\'s Chromium').strip()
    if not re.fullmatch(r'/[A-Za-z0-9/._-]+', path):
        raise V.SetupError(f'browser runner {host.alias}: no usable Chromium path ({path!r})')
    return path


def host_for(t):
    """The cell's browser runner, claimed on first use."""
    with _HOSTS_LOCK:
        host = getattr(t, '_browser_host', None)
        if host is None:
            with t.setup('which console is served'):
                check_console(t)
            with t.setup('claim a linux runner for the browser'):
                from e2e.fixtures import devices
                host = BrowserHost(t, devices.acquire(t, 'browser', 'linux'))
                host.prepare()
            t._browser_host = host
        return host


class BrowserSession:
    """One browser profile on the cell's runner. `host` is the runner Device. Cookies persist between runs."""

    def __init__(self, runner, name, account=None):
        if not re.fullmatch(r'[A-Za-z0-9_-]{1,40}', name):
            raise V.SetupError(f'a browser session name is letters, digits, - and _: {name!r}')
        self.t, self.runner, self.name, self.account = runner.t, runner, name, account
        self.host = runner.device
        label = f'{name}-{runner.number()}'
        self.directory = f'{runner.root}/s/{label}'
        self.state_path = f'{self.directory}/state.json'
        self.out = f'{runner.root}/out/{label}'
        copy = ''
        if account is not None:
            if account.runner is not runner:
                raise V.SetupError('the account lives on another browser runner')
            copy = f' && cp {shlex.quote(account.state_path)} {shlex.quote(self.state_path)}'
        runner.must(f'umask 077; mkdir -p {shlex.quote(self.directory)} {shlex.quote(self.out)}{copy}',
                    'make the session directory')

    def prepare(self, *engines):
        """Install engines now, as setup, instead of at their first run: a row does this before it claims a Mac."""
        for engine in engines:
            self.runner.engine(engine)

    def run(self, script, args=None, env=None, timeout=300):
        """suites/golden/browser/<script>.mjs in this session. env E2E_ENGINE=webkit runs it in WebKit."""
        return self.runner.node(script, args=args, env=env, state=self.state_path, out=self.out, timeout=timeout)


def open_session(t, account=None, name='browser'):
    runner = account.runner if account is not None else host_for(t)
    return BrowserSession(runner, name, account)
