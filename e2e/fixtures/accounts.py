"""t.account(role): a fresh, verified throwaway console account for one cell, deleted afterwards.

The sign-up is the real hosted one (disposable inbox, emailed code) in a browser on the cell's Linux runner.
The address is `gp-<hex>@<disposable domain>`: never a test-NNNN-*/fwd-* name and never a +tag. The password,
the inbox token and the session cookies exist only in 0600 files on that runner; the controller learns the
address (a registered secret) and the account id.

Cleanup is registered before anything exists: it removes every machine of the account, deletes the account
(signing in again when the server asks for a recent sign-in) and proves the session is gone. Only the account can
delete itself, and a pool runner can end under it, so once the sign-up reports the account the controller keeps its
own copy of the login (0600 under E2E_ACCOUNT_STORE, never in a run directory or a log) until the deletion is proven.
A deletion that fails is listed as left behind, with the account id and the command that retries it from any runner
(e2e/tools/delete_account.py).

The disposable mail service and the sign-in provider are third parties with rate limits, so sign-ups of all cell
processes on this controller share a bounded number of slots and are spaced apart. Hitting a limit anyway is
SETUP-FAIL.

One retry exists, for mail the third party lost: when the sign-in page waits for the emailed code and the inbox
never gets it (nor after one resend, for fixture sign-ups), the sign-up runs once more with a fresh inbox after a
cooldown. The result notes it (mail_retry_<role>); losing the second one too is SETUP-FAIL (mail_lost_<role>).
"""
import contextlib
import fcntl
import ipaddress
import json
import os
from pathlib import Path
import re
import secrets
import shlex
import threading
import time
from urllib.parse import urlencode

from e2e.core import config, verdict as V
from e2e.fixtures import browser

# The server limits the sign-in routes to 30 requests a minute with a burst of 10 per client network
# (server/internal/config SignInPerMinute, SignInBurst; W3-NEWCHECKS.md item 1). A sign-up or sign-in costs about two of
# those requests (auth/workos/state, auth/workos/callback), four when it is retried. SIGNUP_SPACING bounds the rate:
# one start every 8 s is at most 7.5 a minute, 15 requests (50% of the limit; 75% when every one is retried), assuming
# the worst case, that every cell shares one network. The slots only bound how many are in flight: a sign-up holds its
# slot for a minute or two, so 3 slots capped the rate near one start in 30 s (audit: 344 min waited over 235 cells)
# while the limit allowed one in 8 s. 8 slots lets the spacing, not the slot count, set the pace; the burst of 10 is
# never reached because starts are spaced.
SIGNUP_SLOTS = int(os.environ.get('E2E_SIGNUP_SLOTS', '8'))
SIGNUP_SPACING = float(os.environ.get('E2E_SIGNUP_SPACING', '8'))  # seconds between two sign-up starts
SLOT_WAIT = 1500
RETRY_SLOT_WAIT = 120  # the second deletion try: a shared slot that is still busy then is the contention again
MAIL_LOST = 'mail_lost'  # what the sign-up driver says when the emailed code never reached the inbox
MAIL_COOLDOWN = 60
LOCKS = Path(os.environ.get('E2E_LOCKS', '~/.cache/pbe2e-golden')).expanduser()
STORE = Path(os.environ.get('E2E_ACCOUNT_STORE', '~/.local/state/pbe2e-golden/accounts')).expanduser()
SECRET_KEY = re.compile('(?i)pass|token|mail|address|secret')  # the login's fields that never reach a log


def kept_login(ref):
    return STORE / f'{ref}.json'


def _try_slot():
    for number in range(max(1, SIGNUP_SLOTS)):
        handle = open(LOCKS / f'signup-{number}.lock', 'a')
        try:
            fcntl.flock(handle, fcntl.LOCK_EX | fcntl.LOCK_NB)
            return handle
        except BlockingIOError:
            handle.close()
    return None


_EGRESS = {}  # runner alias -> the key its sign-ups are spaced by; a runner's address does not change within a run
_EGRESS_LOCK = threading.Lock()


def _network(t, runner):
    """The runner's public egress address, the way the server groups clients (server/internal/httpapi
    resolvedRequestNetwork: the exact client IP, no IPv6 prefix), so runners behind one NAT share one bucket. Learned once
    per runner from the echo URL (config.egress_echo_url); with no answer the cell stops: pacing by alias would hide a
    shared address and bring the 429s back."""
    with _EGRESS_LOCK:
        if runner.alias not in _EGRESS:
            url = config.egress_echo_url()
            try:
                code, out, err = runner.ssh(f'curl -fsS -m 10 {shlex.quote(url)}', timeout=20)
                if code:
                    raise ValueError(f'curl exit {code}')
                _EGRESS[runner.alias] = str(ipaddress.ip_address(out.strip()))
            except (ValueError, OSError) as problem:
                raise V.SetupError(f'cannot learn the public address of runner {runner.alias} from the echo URL ({problem}); '
                                   'fix E2E_EGRESS_ECHO_URL or the runner\'s network') from None
        return _EGRESS[runner.alias]


def _space_out(t, network):
    with open(LOCKS / f'signup-last-{re.sub("[^a-z0-9.-]", "_", network.lower())}', 'a+') as handle:
        fcntl.flock(handle, fcntl.LOCK_EX)
        handle.seek(0)
        try:
            last = float(handle.read().strip() or 0)
        except ValueError:
            last = 0.0
        delay = min(SIGNUP_SPACING, last + SIGNUP_SPACING - time.time())
        if delay > 0:
            t.pause(round(delay, 1), 'keep sign-ups apart for the third-party rate limits')
        handle.seek(0)
        handle.truncate()
        handle.write(str(time.time()))


def _acquire(t, runner, wait=None):
    LOCKS.mkdir(parents=True, exist_ok=True)
    handle = t.wait_until(_try_slot, wait or SLOT_WAIT, 'a free sign-in slot', interval=2, error=V.SetupError)
    try:
        _space_out(t, _network(t, runner))
    except BaseException:
        handle.close()
        raise
    return handle


@contextlib.contextmanager
def signup_slot(t, runner):
    """Hold one of the controller's sign-in slots around a sign-up or sign-in made from `runner`. Waiting is setup time, never test
    time. Every console sign-in counts against one small server-side limit, so cleanup's re-sign-ins use them too."""
    with t.setup('wait for a sign-in slot'):
        handle = _acquire(t, runner)
    try:
        yield
    finally:
        handle.close()  # closing releases the lock


class Account:
    def __init__(self, t, runner, role, ref):
        self.t, self.runner, self.role, self.ref = t, runner, role, ref
        self.directory = f'{runner.root}/accounts/{ref}'
        self.identity_path = f'{self.directory}/identity.json'  # on the runner, 0600
        self.state_path = f'{self.directory}/state.json'  # on the runner, 0600: the account's own session
        self.email = ''
        self.account_id = ''
        self.deleted = False

    def __repr__(self):
        return f'Account({self.role} {self.account_id or self.ref})'

    # ---- what the sign-up told us
    def learned(self, result):
        """Take {email, stored_email, account_id} from a sign-up driver."""
        for address in (result.get('email'), result.get('stored_email')):
            if address:
                self.t.secret(address)
        self.email = result.get('stored_email') or result.get('email') or ''
        if not self.email:
            raise V.SetupError('the sign-up driver did not report the account address')
        self.account_id = result.get('account_id') or ''
        self.t.note(f'account_{self.role}', self.account_id or self.ref)
        self.keep_login()
        return self

    def keep_login(self):
        """The controller's copy of the login. True when it is there. Never raises and never logs what it read."""
        try:
            code, out, _ = self.runner.ssh(f'cat {shlex.quote(self.identity_path)}')
            identity = json.loads(out) if code == 0 else None
            if not isinstance(identity, dict):
                raise ValueError(f'exit {code}')
            for key, value in identity.items():
                if SECRET_KEY.search(key) and isinstance(value, str) and value:
                    self.t.secret(value)
            STORE.mkdir(parents=True, exist_ok=True, mode=0o700)
            os.chmod(STORE, 0o700)
            temporary = kept_login(self.ref).with_suffix('.new')
            temporary.unlink(missing_ok=True)
            with open(os.open(temporary, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600), 'w') as handle:
                json.dump({'account_id': self.account_id, 'role': self.role, 'run': self.t.run_id,
                           'identity': identity}, handle)
            os.replace(temporary, kept_login(self.ref))
        except Exception as problem:  # the type alone: a parse error's text can quote what was read
            self.t.note(f'account_login_not_kept_{self.role}', type(problem).__name__)
            return False
        return True

    def adopt_session(self, session):
        """Make a session's cookies the account's own (after a test signed it up or in again)."""
        self.runner.must(f'umask 077; cp {shlex.quote(session.state_path)} {shlex.quote(self.state_path)}',
                         'keep the account session')

    def fresh_inbox(self):
        """Forget a sign-up whose code never arrived: it never reached the console, so no account exists."""
        self.runner.must(f'rm -f {shlex.quote(self.identity_path)} {shlex.quote(self.state_path)}',
                         'forget the sign-up whose mail was lost')

    # ---- the account's own API session
    def api(self, method, path, body=None, timeout=90):
        """(status, parsed json) with the account's console session. path is under /api/v1."""
        if not path.startswith('/'):
            raise V.SetupError(f'an API path starts with /: {path!r}')
        full = path if path.startswith('/api/') else '/api/v1' + path
        answer = self.runner.node('account_api', args={'method': method.upper(), 'path': full, 'body': body},
                                  state=self.state_path, timeout=timeout)
        self.t.log(f'api[{self.role}] {method.upper()} {full.split("?")[0]} -> {answer["status"]}')
        return answer['status'], answer['json']

    def data(self, method, path, body=None):
        """The `data` of a 2xx answer; anything else is a failed assertion."""
        status, answer = self.api(method, path, body)
        if not 200 <= status < 300:
            error = (answer or {}).get('error') if isinstance(answer, dict) else None
            code = (error or {}).get('code', '') if isinstance(error, dict) else ''
            raise V.CheckFailed(f'{method} /api/v1{path.split("?")[0]} answered {status} {code}')
        return answer.get('data') if isinstance(answer, dict) and 'data' in answer else answer

    def enrollment_token(self):
        """A one-shot machine enrollment token of this account (a registered secret)."""
        data = self.data('POST', '/machine-enrollments', {})
        token = (data or {}).get('bootstrap_token')
        if not token:
            raise V.CheckFailed('POST /api/v1/machine-enrollments answered without a bootstrap_token')
        return self.t.secret(token)

    def machines(self, source=None, max_pages=50):
        """Every machine of the account, following next_cursor through all pages; source 'recipe' or 'direct' lists
        only those paired from a recipe, or not."""
        items, cursor = [], None
        for _ in range(max_pages):
            query = {key: value for key, value in (('source', source), ('cursor', cursor)) if value}
            data = self.data('GET', '/machines' + (f'?{urlencode(query)}' if query else ''))
            if isinstance(data, list):
                return items + data
            for key in ('items', 'machines'):
                if isinstance((data or {}).get(key), list):
                    break
            else:
                raise V.CheckFailed(f'GET /api/v1/machines answered an unexpected shape: {sorted(data or {})}')
            items += data[key]
            cursor = data.get('next_cursor')
            if not cursor:
                return items
        raise V.CheckFailed(f'GET /api/v1/machines has more than {max_pages} pages of machines')

    def approve_cli_login(self, url, timeout=240):
        """Approve a pb login/setup link as this account, in its browser."""
        self.t.secret(url)
        return self.browser(self.t, name=f'approve-{self.role}').run('cli_approve', args={'url': url}, timeout=timeout)

    def browser(self, t=None, name=None):
        """A browser signed in as this account."""
        return browser.open_session(t or self.t, self, name or self.role)

    # ---- the end
    def _delete_once(self, slot_wait):
        """One deletion try. It first uses the session the account holds, which needs no sign-in slot; only when the
        server wants a newer sign-in does it take a slot and sign in again (password and emailed code)."""
        args = {'identity': self.identity_path}
        result = self.runner.node('account_delete', args=dict(args, signin=False), state=self.state_path, timeout=420)
        if not result.get('needs_signin'):
            return result
        handle = _acquire(self.t, self.runner, slot_wait)  # signing in again counts against the shared sign-in limit
        try:
            again = self.runner.node('account_delete', args=args, state=self.state_path, timeout=420)
        finally:
            handle.close()
        for key in ('machines_removed', 'machines_listed'):  # the first run removed some of them already
            again[key] = again.get(key, 0) + result.get(key, 0)
        return again

    def delete(self):
        if self.deleted:
            return
        problem = None
        for attempt in (1, 2):  # cleanup only: nothing is asserted by trying the deletion twice
            try:
                result = self._delete_once(RETRY_SLOT_WAIT if attempt == 2 else None)
                break
            except (V.CheckFailed, V.SetupError) as error:
                problem = error
                self.t.log(f'deleting account {self.role} failed (attempt {attempt}): {error}')
        else:
            self.runner.keep = 'it holds the credentials of a throwaway account that was not deleted'
            kept = kept_login(self.ref).is_file() or self.keep_login()
            retry = (f'retry from any runner: python3 -m e2e.tools.delete_account {self.ref}' if kept else
                     'the controller has no copy of its login: only the runner can delete it')
            raise RuntimeError(f'throwaway account {self.account_id or "(id unknown: sign-up not finished)"} '
                               f'was not deleted ({retry}): {problem}')
        self.deleted = True
        try:
            kept_login(self.ref).unlink(missing_ok=True)
        except OSError as problem:
            self.t.log(f'could not remove the kept login of {self.ref}: {type(problem).__name__}')
        if result.get('never_created'):
            self.t.log(f'account {self.role}: nothing was created, nothing to delete')
            return
        self.t.log(f'account {self.role} {self.account_id} deleted; '
                   f'{result.get("machines_removed", 0)}/{result.get("machines_listed", 0)} machines removed first')
        if result.get('machine_failures'):
            raise RuntimeError(f'the account is deleted but removing machines had failed: {result["machine_failures"]}')


def pending(t, role='owner'):
    """A place for an account that does not exist yet, with its deletion already registered. For tests whose
    behaviour is the sign-up itself: pass account.identity_path to the driver, then account.learned(result)."""
    if not re.fullmatch(r'[a-z0-9-]{1,24}', role):
        raise V.SetupError(f'a role is lowercase letters, digits and -: {role!r}')
    runner = browser.host_for(t)
    account = Account(t, runner, role, f'{role}-{secrets.token_hex(4)}')
    runner.must(f'umask 077; mkdir -p {shlex.quote(account.directory)}', 'make the account directory')
    t.cleanup(account.delete, f'delete the throwaway account {role}')
    return account


def retry_lost_mail(t, account, sign_up):
    """sign_up(attempt) with attempt 1, and once more with 2 only when the code mail was lost on the way."""
    try:
        return sign_up(1)
    except V.SetupError as error:
        if MAIL_LOST not in str(error):
            raise
    t.note(f'mail_retry_{account.role}', 'the code never reached the inbox; one more sign-up with a fresh inbox')
    account.fresh_inbox()
    t.pause(MAIL_COOLDOWN, 'cooldown after a lost verification mail')
    try:
        return sign_up(2)
    except V.SetupError as error:
        if MAIL_LOST in str(error):
            t.note(f'mail_lost_{account.role}', 'the code of the second sign-up did not arrive either')
        raise


def create(t, role='owner'):
    """A signed-up, verified account. Called inside t.setup by t.account()."""
    account = pending(t, role)
    with signup_slot(t, account.runner):
        result = retry_lost_mail(t, account, lambda attempt: account.runner.node(
            'account_signup', args={'identity': account.identity_path}, state=account.state_path, timeout=480))
    if result.get('code_resent'):
        t.note(f'signup_code_resent_{role}', 'the first verification code never arrived; one resend was used')
    if result.get('password_resubmitted'):
        t.note(f'signup_password_resubmitted_{role}', 'the hosted password step did not advance; submitted once more')
    return account.learned(result)
