"""G-01: a stranger signs up on the console and lands on a first-run page that names Add machine."""
from e2e.core import platforms as P
from e2e.core.meta import golden
from e2e.fixtures import accounts


@golden('G-01', title='Sign up (new email, verification) lands signed in on /; first-run page names Add machine',
        platforms=(P.WEB,),
        asserts=['the hosted sign-up with the emailed code returns to / signed in as that address',
                 'the account exists (GET /api/v1/me), with no machines',
                 'the first-run page names Add machine and its dialog shows an install command',
                 'no 5xx and no dead end anywhere on the way'],
        timeout=1500, needs=['browser'],
        breaks={'state-lost': "the console's sign-in state is gone when the provider returns, so sign-in cannot complete"})
def run(t):
    with t.setup('a place for the new account'):
        account = accounts.pending(t, 'owner')
    broken = t.broken('state-lost')
    visitors = []

    def sign_up(attempt):
        visitors.append(t.browser(name=f'visitor-{attempt}'))  # a stranger: no stored state
        return visitors[-1].run('g01_signup', args={'identity': account.identity_path, 'loseState': broken},
                                timeout=600)

    with accounts.signup_slot(t, account.runner):
        with t.step('sign up and land on the first-run page'):
            result = accounts.retry_lost_mail(t, account, sign_up)
    account.learned(result)
    account.adopt_session(visitors[-1])
    with t.step('the account exists'):
        status, answer = account.api('GET', '/me')
        t.equal(status, 200, 'GET /api/v1/me of the new account')
        t.check((answer['data'].get('email') or '').lower() == account.email.lower(),
                'the new account answers /me with another address')
        t.equal(account.machines(), [], 'machines of the brand-new account')
