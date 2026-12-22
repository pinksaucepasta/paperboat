"""G-29: the Network page and the Services tab of a brand-new account."""
from e2e.core import platforms as P
from e2e.core.meta import golden


@golden('G-29', title='New account Services and Network tabs: empty states and the add-domain action',
        platforms=(P.WEB,),
        asserts=['/?tab=services, /network/domains and /network/regions each render their empty state and its action with no blank panel',
                 'the Domains block shows its empty state and the Add domain action, also via /network/domains#domains, and still does after the page reads the domains again',
                 'Add domain opens a form (or says what plan it needs), not an error', 'no 5xx'],
        timeout=600, needs=['account', 'browser'],
        breaks={'domains-api-down': 'the domains API answers 503'})
def run(t):
    account = t.account()
    session = t.browser(account, name='network')
    broken = t.broken('domains-api-down')
    with t.step('the network page of a new account'):
        result = session.run('g29_network', args={'breakDomains': broken}, timeout=420)
    t.note('add_domain_dialog', result)
