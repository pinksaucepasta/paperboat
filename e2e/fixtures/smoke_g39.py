"""G-39 wraps tools/device-smoke scripts instead of porting them: they run as they are, on the cell's own machine (staged
the way smoke.sh and gap_rows.sh stage them) or on the controller, and what they print becomes golden asserts.

Three shapes of result, all parsed here:
  * a receipt line `{"check": ..., "status": "PASS|FAIL", ...}` (machine_lifecycle.py, reset_lifecycle.py, team_*.py),
  * `PASS name` / `FAIL name: detail` lines and a final `RESULT PASS|FAIL ...` (team_business.py),
  * `{"check", "status", "detail", "seconds"}` from `fixture_checks.py <name>` (billing_checks.py).
The exit code is the first judge; a receipt or line that says FAIL fails the step whatever the exit code was.

Fixtures that are not throwaway (the smoke's operator, member and SSO console sessions, its paid team) are read through
config settings, copied once to the cell's own browser runner (never to a device), and removed with the cell."""
import contextlib
import dataclasses
import fcntl
import json
import os
from pathlib import Path
import re
import shlex
import subprocess
import sys
import threading
import time
import urllib.error
import urllib.request

from e2e.core import config, platforms as P, verdict as V
from e2e.fixtures import accounts, browser

STAGE = 'pbts'
STAGE_BOUND = 180
LINE = re.compile(r'^(PASS|FAIL) (.*)$')
TAIL = 700


@dataclasses.dataclass
class Run:
    code: int
    output: str

    @property
    def receipts(self):
        found = []
        for line in self.output.splitlines():
            line = line.strip()
            if line.startswith('{'):
                try:
                    value = json.loads(line)
                except ValueError:
                    continue
                if isinstance(value, dict):
                    found.append(value)
        return found

    def receipt(self, check):
        """The last receipt of `check`, or None."""
        return next((item for item in reversed(self.receipts) if item.get('check') == check), None)

    def lines(self):
        """[(verdict, text)] of the PASS/FAIL lines a script printed."""
        return [(match[1], match[2].strip()) for match in map(LINE.match, self.output.splitlines()) if match]

    def failed(self):
        """Every failure the script itself reported: FAIL lines and receipts whose status/verdict is FAIL."""
        found = [f'FAIL {text}' for kind, text in self.lines() if kind == 'FAIL']
        for item in self.receipts:
            if 'FAIL' in (item.get('status'), item.get('verdict')):
                found.append(json.dumps(item)[:400])
        return found

    def detail(self):
        return '; '.join(self.failed()[:4]) or self.output.strip()[-TAIL:]


def expect(t, run, what, check=None):
    """The step's assertion: exit 0, nothing the script called FAIL, and (with `check`) its PASS receipt."""
    t.check(run.code == 0, f'{what}: exit {run.code}: {run.detail()}')
    t.check(not run.failed(), f'{what}: {run.detail()}')
    if check:
        item = run.receipt(check)
        t.check(item is not None and item.get('status') == 'PASS', f'{what}: no PASS receipt {check!r}: {run.detail()}')
        return item
    return None


def stage(t, device):
    """tools/device-smoke's python files, unpacked in a private directory of the device (smoke.sh `stage`). -> its path."""
    directory = getattr(device, 'smoke_tools', None)
    if directory:
        return directory
    done = subprocess.run([sys.executable, str(config.DEVICE_SMOKE / 'stage_fixtures.py'), str(config.DEVICE_SMOKE)],
                          capture_output=True, timeout=120, check=False, stdin=subprocess.DEVNULL)
    if done.returncode or not done.stdout:
        raise V.SetupError(f'cannot pack tools/device-smoke: exit {done.returncode}')
    directory = f'{device.workdir}/{STAGE}'
    device.sh(f'umask 077; rm -rf {shlex.quote(directory)} && mkdir -p {shlex.quote(directory)} && '
              f'tar -xzf - -C {shlex.quote(directory)}', timeout=STAGE_BOUND, input=done.stdout).ok()
    t.cleanup(lambda: device.sh(f'rm -rf {shlex.quote(directory)}', timeout=60), f'remove the smoke scripts from {device.label}')
    device.smoke_tools = directory
    return directory


def run(t, device, script, *args, env=None, input=None, limit=900):
    """`python3 script args` on the device in the staged directory, as gap_rows.sh runs a row: the device is the one
    under test (PB_SMOKE_ALLOW_REAL_HOME), and a row over its limit gets SIGINT first so it can clean up."""
    directory = stage(t, device)
    words = ' '.join(shlex.quote(str(word)) for word in args)
    command = (f'cd {shlex.quote(directory)} && PB_SMOKE_ALLOW_REAL_HOME=1 timeout -s INT -k 60 {int(limit)} '
               f'python3 {shlex.quote(script)} {words}')
    done = device.sh(command, timeout=int(limit) + 150, input=input, env=env)
    return Run(done.code, f'{done.stdout}\n{done.stderr}')


def registration(device):
    """This machine's machine-registration.json: machine_id, account_id, ... (no secrets).

    The runtime root is statedir.RuntimeDir() (cli/internal/hostruntime/statedir: Base()/user/runtime): the
    system base per platform, read as root where its parent dirs are not the ssh user's to traverse."""
    if device.is_windows:
        text = device.sh("Get-Content -LiteralPath '$env:ProgramData\\Paperboat\\user\\runtime\\machine-registration.json' -Raw",
                         timeout=60).ok().stdout
    elif device.platform == P.MACOS:
        text = device.sh("sudo -n cat '/Library/Application Support/Paperboat/user/runtime/machine-registration.json'",
                         timeout=60).ok().stdout
    else:
        text = device.sh("sudo -n cat '/var/lib/paperboat/user/runtime/machine-registration.json'", timeout=60).ok().stdout
    return json.loads(text)


def latest_registration(t, device, earlier):
    """registration(device), or the record read before a `pb reset` that no `pb pair` followed (earlier: [record])."""
    try:
        return registration(device)
    except Exception:  # noqa: BLE001 - without an earlier record the read's own error is the answer
        if not earlier:
            raise
        t.log('the peer has no registration since its reset: revoking the record it had before')
        return earlier[0]


def controller(t, script, *args, limit=1800, env=None):
    """A smoke script that runs on this controller (fixture_checks.py, team_business.py): -> Run."""
    command = ['bash' if script.endswith('.sh') else sys.executable, str(config.DEVICE_SMOKE / script), *map(str, args)]
    t.log(f'controller: {script} {" ".join(map(str, args))[:300]}')
    try:
        done = subprocess.run(command, cwd=config.DEVICE_SMOKE, capture_output=True, text=True, timeout=limit,
                              stdin=subprocess.DEVNULL, check=False, env={**os.environ, **(env or {})})
    except subprocess.TimeoutExpired as error:
        out = (error.stdout or b'')
        out = out.decode(errors='replace') if isinstance(out, bytes) else out
        return Run(124, f'{t.redact(out)[-3000:]}\ntimed out after {limit}s')
    output = t.redact(f'{done.stdout}\n{done.stderr}')
    t.log(f'controller: {script} exit={done.returncode}\n{output[-3000:]}')
    return Run(done.returncode, output)


# ---- the smoke's non-throwaway fixtures, through config settings
def smoke_team():
    return config.setting('E2E_SMOKE_TEAM', 'PAPERBOAT_SMOKE_TEAM')


def sso_team():
    """The smoke's SSO fixture team: owned by the operator, its WorkOS organization has the verified domain and the active
    SAML connection of the sso_idp fixture, and it has the SSO and SCIM add-ons."""
    return config.setting('E2E_SSO_TEAM', 'SMOKE_SSO_TEAM', default='paperboat-smoke-sso')


LOCKS = Path(os.environ.get('E2E_FIXTURE_LOCKS') or Path.home() / '.cache' / 'paperboat-e2e' / 'locks')


@contextlib.contextmanager
def team_lock(t, team):
    """The one cross-copy lock of a shared fixture team (an flock on the controller every cell runs on): the copies of a
    row that switch Require SSO, exemptions and group roles on it take turns only for those steps."""
    LOCKS.mkdir(parents=True, exist_ok=True)
    path = LOCKS / f'team-{re.sub(r"[^a-z0-9-]", "_", team)}.lock'
    started = time.monotonic()
    with open(path, 'a') as handle:
        t.log(f'waiting for the {team} lock')
        fcntl.flock(handle, fcntl.LOCK_EX)
        waited = time.monotonic() - started
        t.log(f'holding the {team} lock (waited {waited:.0f}s)')
        t.note('sso_team_lock_wait_s', round(waited))
        try:
            yield
        finally:
            fcntl.flock(handle, fcntl.LOCK_UN)
            t.log(f'released the {team} lock')


def set_jit(t, token, team, on=True, opener=urllib.request.urlopen):
    """JIT provisioning on the SSO team (the API; pb has no command for it), so the SSO user is made a member by signing
    in. -> the team's JIT setting after the call."""
    request = urllib.request.Request(f'{config.api_url()}/v1/teams/{team}/identity/sso', method='PUT',
                                     data=json.dumps({'jit': bool(on)}).encode(),
                                     headers={'Authorization': f'Bearer {token}', 'Content-Type': 'application/json',
                                              'User-Agent': 'paperboat-e2e'})
    try:
        with opener(request, timeout=60) as response:
            body = json.loads(response.read() or b'{}')
    except urllib.error.HTTPError as problem:
        raise V.CheckFailed(f'setting JIT on {team}: HTTP {problem.code}') from None
    data = body.get('data', body) if isinstance(body, dict) else {}
    return bool((data.get('sso') or {}).get('jit'))


def operator_state():
    return Path(config.setting('E2E_SMOKE_OPERATOR_STATE', 'SMOKE_OPERATOR_STATE')).expanduser()


def member_state():
    return Path(config.setting('E2E_SMOKE_MEMBER_STATE', 'SMOKE_MEMBER_STATE')).expanduser()


def s3_keys():
    """Paths (never read here) of the S3 fixture's two keys on the controller."""
    home = Path.home()
    return home / '.f19-s3ak', home / '.f19-s3sk'


def s3_image():
    return config.setting('E2E_S3_IMAGE', 'SMOKE_F19_S3_IMAGE', default='ghcr.io/versity/versitygw:latest')


STRIPE_SETTINGS = (('E2E_STRIPE_SANDBOX_HOST', 'SMOKE_STRIPE_SANDBOX_HOST'),
                   ('E2E_STRIPE_SANDBOX_KEY_FILE', 'SMOKE_STRIPE_SANDBOX_KEY_FILE'))


FIXTURE_SETTINGS = ('SMOKE_CONSOLE_ORIGIN', 'SMOKE_PW_CHROMIUM', 'SMOKE_FIXTURE_HOST', 'SMOKE_FIXTURE_PB')


def require_stripe_sandbox():
    """billing_checks.py's sandbox actions (renewal failure, refund) ssh to the host that holds the sandbox key. Without
    these two settings the row cannot run them: SETUP-FAIL naming both, never a skip."""
    missing = []
    for env, smoke in STRIPE_SETTINGS:
        try:
            config.setting(env, smoke)
        except V.SetupError:
            missing.append(smoke)
    if missing:
        raise V.SetupError(f'the Stripe sandbox checks need {" and ".join(missing)} (operator-local targets.json smoke '
                           'values, or E2E_STRIPE_SANDBOX_HOST / E2E_STRIPE_SANDBOX_KEY_FILE)')
    # fixture_checks.Machines() reads these as ENV[...]: a missing one would be a KeyError, i.e. a FAIL, not a SETUP-FAIL
    missing = [name for name in FIXTURE_SETTINGS if not config.setting(name, name, default='')]
    if missing:
        raise V.SetupError(f'the billing checks need the smoke settings {", ".join(missing)} (operator-local targets.json)')


def require_s3_keys():
    """The S3 fixture's key files must exist; their contents are never read here."""
    missing = [str(path) for path in s3_keys() if not path.is_file()]
    if missing:
        raise V.SetupError(f'the audit stream S3 check needs the key files {", ".join(missing)}')


def stripe_env():
    """The values billing_checks.py reads as SMOKE_*, as this harness has them (the key file stays a path)."""
    return {smoke: config.setting(env, smoke) for env, smoke in STRIPE_SETTINGS}


# ---- a fixture's console session as an Account on the cell's browser runner
def fixture_account(t, role, source):
    """An accounts.Account whose session is a private copy of `source` on the cell's browser runner: approves pb logins,
    makes enrollment tokens and mints API tokens like any account, and is never deleted (it is not the cell's)."""
    runner = browser.host_for(t)
    try:
        data = Path(source).read_bytes()
    except OSError as problem:
        raise V.SetupError(f'the {role} fixture session {source} is not readable: {type(problem).__name__}') from None
    account = accounts.Account(t, runner, role, f'fixture-{role}-{t.tag}')
    account.state_path = f'{runner.root}/accounts/fixture-{role}.json'
    runner.must(f'umask 077; cat > {shlex.quote(account.state_path)}', f'stage the {role} fixture session', input=data)
    return account


def mint_token(t, account, name):
    """A 1-day personal API token of `account`, registered as a secret first (browser/github_fixture_token.mjs)."""
    answer = account.runner.node('github_fixture_token', args={'name': name}, state=account.state_path, timeout=180)
    return t.secret(answer['secret'])


class Background(threading.Thread):
    """A smoke script that takes long and needs nothing the main body uses runs beside it. Only the controller's
    subprocesses and the cell's own devices are touched in here; assertions are made by whoever calls result()."""

    def __init__(self, work):
        super().__init__(daemon=True)
        self.work, self.value, self.problem = work, None, None
        self.start()

    def run(self):
        try:
            self.value = self.work()
        except BaseException as problem:  # reported where the result is read
            self.problem = problem

    def result(self):
        self.join()
        if self.problem is not None:
            raise self.problem
        return self.value


# ---- the audit stream's S3 store: versitygw on the cell's own Linux host
S3_PORT = 7070
S3_BUCKET = 'audit'
S3_ROOT = '/tmp/vgw'
DOCKER = 'sudo -n docker'


def ssh_prefix(device, *environment):
    """What team_business.py takes as --cmd: ssh to the device, then `env NAME=value ...` so pb finds its user manager."""
    parts = [shlex.quote(word) for word in device.host.argv('')[:-1]]
    return ' '.join([*parts, *(['env', *map(shlex.quote, environment)] if environment else [])])


def s3_run_command(name, image, env_file):
    """versitygw on the host's loopback, as fixture_checks.s3_store runs it in the machine's network namespace: the
    machine reaches it at 127.0.0.1:7070, nothing else can."""
    start = f'mkdir -p {S3_ROOT}/{S3_BUCKET} && exec versitygw --port 127.0.0.1:{S3_PORT} posix --nometa {S3_ROOT}'
    return (f'{DOCKER} pull -q {shlex.quote(image)} >/dev/null && {DOCKER} run -d --name {shlex.quote(name)} '
            f'--network host --env-file {shlex.quote(env_file)} --entrypoint sh {shlex.quote(image)} -c {shlex.quote(start)} '
            f'>/dev/null; rc=$?; rm -f {shlex.quote(env_file)}; exit $rc')


def start_s3(t, device, name):
    """The store, its keys on the machine (0600, by the names team_business.py reads) and their removal. The key values
    travel on stdin and are registered as secrets first; nothing prints them. -> the --s3-list-cmd prefix."""
    access, secret = (path.read_text().strip() for path in s3_keys())
    t.secret(access), t.secret(secret)
    env_file = f'{device.workdir}/{name}.env'
    t.cleanup(lambda: device.sh(f'{DOCKER} rm -f {shlex.quote(name)} >/dev/null 2>&1; rm -f {shlex.quote(env_file)} '
                                '"$HOME/.f19-s3ak" "$HOME/.f19-s3sk"', timeout=120), f'the S3 store {name} on {device.label}')
    device.sh(f'umask 077; cat > {shlex.quote(env_file)}', input=(
        f'ROOT_ACCESS_KEY_ID={access}\nROOT_SECRET_ACCESS_KEY={secret}\nVGW_REGION=eu-central-1\n'), timeout=60).ok()
    device.sh(s3_run_command(name, s3_image(), env_file), timeout=420).ok()
    ready = device.sh(f'for i in $(seq 30); do curl -s -o /dev/null http://127.0.0.1:{S3_PORT}/ && exit 0; sleep 1; done; '
                      f'{DOCKER} logs --tail 5 {shlex.quote(name)} 2>&1; exit 1', timeout=90)
    if ready.code:
        raise V.SetupError(f'the S3 store did not start on {device.label}: {t.redact(ready.stdout)[-300:]}')
    for key, value in ((".f19-s3ak", access), (".f19-s3sk", secret)):
        device.sh(f'umask 077; cat > "$HOME/{key}"', input=value, timeout=60).ok()
    return f'{ssh_prefix(device)} {DOCKER} exec -i {shlex.quote(name)}'
