"""G-28: the marketing site as a stranger sees it.

/pricing has no button literally named "Sign up": its plan actions lead to the console, so the row's
"/pricing -> Sign up" is asserted as: that call to action reaches a page that offers Sign up."""
from urllib.parse import urlsplit

from e2e.core import config, platforms as P
from e2e.core.meta import golden


def own_domains():
    """The registered domains of the product's public addresses: links under them are ours, not a third party's."""
    addresses = (config.marketing_origin(), config.docs_url(), config.install_url())
    return sorted({'.'.join(urlsplit(address).hostname.split('.')[-2:]) for address in addresses})


@golden('G-28', title='Marketing: pricing → sign up, docs quickstart, status, legal, 404, all links, no placeholders',
        platforms=(P.WEB,),
        asserts=['/pricing names the plans and its call to action reaches a page offering Sign up',
                 '/docs shows the Quickstart with a command; /status reaches the status page',
                 'every legal page and report-abuse renders; an unknown address shows the 404 page with status 404',
                 'every link on those pages answers (a third party refusing bots is recorded, not passed over '
                 'silently; a third party\'s 5xx is SETUP-FAIL); no placeholder text; no 5xx'],
        timeout=600, needs=['browser'],
        breaks={'docs-gone': 'the docs page answers 404'})
def run(t):
    session = t.browser(name='stranger')
    broken = t.broken('docs-gone')
    with t.step('the marketing site'):
        result = session.run('g28_site', args={'marketing': config.marketing_origin(), 'domains': own_domains(), 'breakDocs': broken},
                             timeout=480)
    t.note('links_checked', result.get('links'))
    t.note('third_party_links_unverified', '; '.join(result.get('unverified', [])) or 'none')
