"""G-20: what a fresh Free account sees on /billing and /usage."""
from e2e.core import platforms as P
from e2e.core.meta import golden


@golden('G-20', title='/billing on Free: plan, allowance, usage, upgrade; /usage same period',
        platforms=(P.WEB,),
        asserts=['/billing shows Plan Free with the allowance, usage and machine limit the billing API reports',
                 'the upgrade offer names Pro at $8/month and opens only after the purchase terms are ticked',
                 "/usage's allowance card shows the same amounts and the same reset date",
                 'no 5xx on a fresh account'],
        timeout=600, needs=['account', 'browser'],
        breaks={'wrong-allowance': 'the billing data the page renders has another allowance than the billing API reports'})
def run(t):
    account = t.account()
    session = t.browser(account, name='billing')
    broken = t.broken('wrong-allowance')
    with t.step('billing and usage of a fresh account'):
        session.run('g20_billing', args={'wrongAllowance': broken}, timeout=420)
