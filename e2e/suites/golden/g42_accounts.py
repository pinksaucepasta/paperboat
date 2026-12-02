"""G-42: the console's account pages read cleanly, a +tag alias of an existing address is refused, and an account deletes itself.

Wraps tools/device-smoke fresh_account.mjs (sign-up, deletion with the sign-in-again rule), plus_alias_signup.mjs (the
refusal naming the existing address) and the console page checks of console_pages.py, on the cell's browser runner
(fixtures/smoke_g42.py). The deletion and the sign-up use the row's own throwaway account; the page checks only read the
cell's shared account."""
from e2e.core import platforms as P
from e2e.core.meta import golden
from e2e.fixtures import browser, smoke_g42 as S

SIGNED_OUT = '{"cookies":[],"origins":[]}'  # a storage state with no session: the page checks must find no account


@golden('G-42', title='Accounts: console account pages, sign-up, +tag alias refused, account deletion',
        platforms=(P.WEB,),
        asserts=['the console pages read cleanly for the shared account: layout and vault, answers readable, Requests menu '
                 '(check-layout, check-answers-readable, check-requests-menu)',
                 'a throwaway account signs up and lands signed in (/api/v1/me 200)',
                 'a +tag alias of that account\'s address is refused at sign-up, the refusal names the existing address, and no session is made',
                 'the throwaway account is deleted through Delete account, signing in again when asked (204), and is signed out',
                 'no 5xx or raw error on the pages checked'],
        timeout=3600, needs=['account', 'browser'],
        breaks={'signed-out-pages': 'the page checks run with a session that holds no account'})
def run(t):
    account = t.account()
    session = t.browser(account, name='accounts')
    host = browser.host_for(t)
    with t.setup('stage the account checks on the browser runner'):
        S.stage(host)
    state = session.state_path
    if t.broken('signed-out-pages'):
        state = f'{host.root}/accounts/signed-out.json'
        host.must(f"printf %s '{SIGNED_OUT}' > {state}", 'write the sabotage session')

    for name in S.PAGE_CHECKS:
        with t.step(f'console page check {name}', independent=True):
            code, out, err = S.run(host, name, env={'STATE': state}, timeout=300)
            t.log(f'{name} exit={code}\n{out[-2000:]}\n{err[-1000:]}')
            failures = S.page_failures(name, code, out)
            t.check(not failures, '; '.join(failures)[:1500])

    directory = S.own_directory(host, 'delete')
    t.cleanup(lambda: S.remove_if_signed_up(host, directory), f'the throwaway account on {host.alias}')
    with t.step('a throwaway account signs up and lands signed in'):
        code, out, err = S.run(host, 'fresh_account.mjs', ('signup', directory), timeout=900)
        t.log(f'fresh_account signup exit={code}\n{err[-1500:]}')
        t.check(code == 0 and 'fresh account signed up' in out, f'sign-up failed (exit {code}): {(err or out).strip()[-400:]}')

    with t.step('a +tag alias of the account\'s address is refused, naming the existing address'):
        code, out, err = S.run(host, 'plus_alias_signup.mjs', (directory,), timeout=300)
        t.log(f'plus_alias_signup exit={code}\n{out[-1500:]}\n{err[-1000:]}')
        failures = [f'{text}' for ok, text in S.account_steps(out) if not ok]
        t.check(not failures and code == 0, '; '.join(failures)[:1500] or f'plus-alias check exit {code}')

    with t.step('the throwaway account is deleted, signing in again when asked'):
        code, out, err = S.run(host, 'fresh_account.mjs', ('delete', directory), timeout=1000)
        t.log(f'fresh_account delete exit={code}\n{err[-1500:]}')
        t.check(code == 0 and 'fresh account deleted' in out, f'deletion failed (exit {code}): {(err or out).strip()[-400:]}')
        host.must(f'rm -f {directory}/account.json {directory}/state.json', 'forget the deleted account')
