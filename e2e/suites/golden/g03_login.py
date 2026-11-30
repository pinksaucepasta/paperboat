"""G-03: pb login approved in the browser signs this computer in as that account; another account's approval of a
later sign-in is refused with a message that names both accounts and the way out.

The refusal is the CLI's (the server accepts any signed-in account's approval; pb compares it with the account
this computer is signed in as), so it is asserted on what pb says and on what pb stays signed in as."""
import json

from e2e.core import platforms as P
from e2e.core.meta import golden
from e2e.fixtures import devices
from e2e.suites.golden import common


def start_login(t, device, *extra):
    process = device.spawn_pb('login', '--no-browser', '--json', *extra)
    match = process.expect(r'"approval_url"\s*:\s*("(?:[^"\\]|\\.)*")', 90)
    return process, t.secret(json.loads(match[1]))


def approve(t, session, url, account):
    session.run('g03_authorize', args={'url': url, 'email': account.email}, timeout=240)


def signed_in_as(t, device, account, when):
    status = common.pb_json(t, device, 'auth', 'status', '--json')
    t.check(status.get('signed_in') is True, f'pb auth status {when}: not signed in')
    email = ((status.get('account') or {}).get('email') or '').lower()
    t.check(email == account.email.lower(), f'pb auth status {when}: signed in as another account')


@golden('G-03', title='pb login: browser approval, auth status; wrong-account approval refused',
        platforms=P.HOSTS,
        asserts=['the approval page names the signed-in account and shows the code of the terminal link',
                 'after approval pb login exits 0 and pb auth status is signed in as that account',
                 'a sign-in again approved by another account is refused: non-zero exit, a message naming both '
                 'accounts and --change-account, and the computer stays signed in as the first account'],
        timeout=900, needs=['accounts:2', 'devices:1', 'browser'],
        breaks={'forgot-account': 'the computer is signed out first, so pb no longer knows which account to expect'})
def run(t):
    owner = t.account('owner')
    other = t.account('other')
    device = t.device('client')
    with t.setup('install the build under test'):
        devices.install(t, device).ok()
    owner_browser = t.browser(owner, name='owner')
    other_browser = t.browser(other, name='other')

    with t.step('pb login approved by the owner'):
        process, url = start_login(t, device)
        approve(t, owner_browser, url, owner)
        result = process.wait(120)
        t.check(result.code == 0, f'pb login exit {result.code}: {(result.stdout + result.stderr)[-800:]}')
        signed_in_as(t, device, owner, 'after pb login')

    extra = ['--reauth']
    if t.broken('forgot-account'):
        device.pb('auth', 'logout', timeout=60).ok()
        extra = []

    with t.step('the wrong account approves and pb refuses'):
        process, url = start_login(t, device, *extra)
        approve(t, other_browser, url, other)
        result = process.wait(150)
        said = result.stdout + result.stderr
        t.check(result.code != 0, 'pb accepted the approval of another account (exit 0)')
        for wanted, why in (('This computer is signed in as', 'does not say which account this computer is'),
                            (owner.email.lower(), 'does not name the current account'),
                            (other.email.lower(), 'does not name the approving account'),
                            ('--change-account', 'does not say how to switch on purpose')):
            t.check(wanted.lower() in said.lower(), f'the refusal {why}: {said[-900:]}')

    with t.step('the computer stays signed in as the first account'):
        signed_in_as(t, device, owner, 'after the refused approval')
