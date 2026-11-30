"""G-02: sign out, sign in again and an expired session both come back to the same deep page."""
from e2e.core import platforms as P
from e2e.core.meta import golden


@golden('G-02', title='Sign out, sign in again, expired session returns to the same deep page',
        platforms=(P.WEB,),
        asserts=['sign-out ends the server session: /me is 401, also for the saved cookie replayed',
                 'a deep page while signed out asks to sign in and then shows that same page',
                 'with the session cookie cleared, a deep link re-authenticates to the same page',
                 'an open page whose session expired re-authenticates to the page being opened',
                 'never a blank page or a redirect loop; no 5xx'],
        timeout=900, needs=['account', 'browser'],
        breaks={'return-lost': "the console's return-to cookie is lost while the visitor signs in again"})
def run(t):
    account = t.account()
    session = t.browser(account, name='session')
    broken = t.broken('return-lost')
    with t.step('sign out, sign in again, expire'):
        session.run('g02_session', args={'identity': account.identity_path, 'breakReturn': broken}, timeout=780)
