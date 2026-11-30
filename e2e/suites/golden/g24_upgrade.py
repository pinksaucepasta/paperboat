"""G-24: Free to Pro through the Stripe sandbox (test card 4242 only; a Checkout that is not test-mode is refused
before anything is typed). The throwaway account's deletion ends its test subscription."""
from e2e.core import platforms as P
from e2e.core.meta import golden


@golden('G-24', title='Free → Pro: sandbox Checkout, paid plan card, receipt, limits raised, reload keeps it',
        platforms=(P.WEB,),
        asserts=['Upgrade opens a Stripe test-mode Checkout; the 4242 card pays it and returns to /billing',
                 '/billing shows Pro · $8/month with a renewal date and 100 GB',
                 'the billing API says active pro-month with a higher allowance and at least one higher limit',
                 'a reload keeps the plan; /usage matches it',
                 "the billing portal's invoice history lists the paid $8.00 invoice", 'no 5xx'],
        timeout=900, needs=['account', 'browser'],
        breaks={'never-paid': 'the Checkout is abandoned without paying'})
def run(t):
    account = t.account()
    session = t.browser(account, name='buyer')
    broken = t.broken('never-paid')
    with t.step('upgrade to Pro'):
        session.run('g24_upgrade', args={'abandon': broken}, timeout=720)
