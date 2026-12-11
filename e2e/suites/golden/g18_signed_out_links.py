"""G-18: a Free account's public preview and tunnel addresses opened in a browser, signed out and as the owner."""
from e2e.core import platforms as P
from e2e.core.meta import golden
from e2e.suites.golden import common

SERVE_BOUND = 120  # publication plus the public name reaching an edge
ENGINES = ('chromium', 'webkit')


def confirmed(t, machine, *args):
    """pb destructive commands take --yes when they cannot ask on a terminal."""
    return common.pb_json(t, machine, *args, '--yes', '--json', timeout=150)


@golden('G-18', title='Signed-out visitor of a Free public preview/tunnel gets sign-in; the owner gets the origin',
        platforms=P.HOSTS,
        asserts=['a preview and a tunnel of a Free account publish a public URL from the platform',
                 'a signed-out browser visitor reaches the sign-in page: no 5xx, never the origin body',
                 'the signed-in owner opening the same URL gets the origin with status 200',
                 'both in Chromium and WebKit',
                 'with the local app stopped, both URLs answer 502 `origin_refused`, never the body: typed '
                 'answers, not untyped server faults'],
        timeout=1200, needs=['account', 'devices:1', 'browser'],
        breaks={'origin-down': 'the local server is stopped before the owner opens the links'})
def run(t):
    account = t.account()
    stranger = t.browser(name='stranger')
    owner = t.browser(account, name='owner')
    with t.setup('the browser engines'):
        owner.prepare(*ENGINES)
    machine = common.single(t, account)
    marker = f'PB_GATE_{t.unique("body")}'
    with t.setup('a local web server on the machine'):
        port = machine.serve_http(marker)

    with t.step('publish a preview and a tunnel'):
        preview = common.pb_json(t, machine, 'preview', str(port), '--background', '--ttl', '30m', '--json', timeout=180)
        preview_url = (preview.get('url') or preview.get('endpoint') or '').rstrip('/')
        t.check(preview_url.startswith('https://'), f'pb preview gave no https address: {sorted(preview)}')
        if preview.get('id'):
            t.cleanup(lambda: machine.pb('preview', 'stop', preview['id'], timeout=60), 'stop the preview')
        created = common.pb_json(t, machine, 'tunnel', 'create', t.unique('gate'), '--port', str(port),
                                 '--duration', '30m', '--wait', '--timeout', '90s', '--json', timeout=150)
        identity = created['tunnel']['id']
        t.cleanup(lambda: confirmed(t, machine, 'tunnel', 'delete', identity), f'tunnel {identity}')
        urls = {'preview': preview_url + '/', 'tunnel': created['tunnel']['stable_endpoint'].rstrip('/') + '/'}
        t.note('public_urls', ' '.join(urls.values()))

    def visit(who, session, engine):
        session.run('g18_visit', args={'urls': urls, 'marker': marker, 'who': who}, env={'E2E_ENGINE': engine},
                    timeout=420)

    for engine in ENGINES:
        with t.step(f'{engine}: the signed-out visitor gets the sign-in page'):
            t.wait_until(lambda: _answers(urls), SERVE_BOUND, 'both addresses answer without a gateway error',
                         interval=3)
            visit('stranger', stranger, engine)

    if t.broken('origin-down'):
        machine.stop_http(port)

    for engine in ENGINES:
        with t.step(f'{engine}: the owner gets the origin'):
            visit('owner', owner, engine)

    if not t.broken('origin-down'):
        with t.step('the local app stopped: both URLs answer the typed origin page, never the body'):
            machine.stop_http(port)
            for kind, url in urls.items():
                t.wait_until(common.typed(url, 502, 'origin_refused', 'Nothing is listening'), 60,
                             f'{kind} {url} to answer origin_refused with the app stopped', interval=2)


def _answers(urls):
    """The publication reached an edge: an anonymous request is no longer 'no such host' or a not-yet-routed 404."""
    for kind, url in urls.items():
        status, _, _ = common.fetch(url)
        assert status and status not in (404, 502, 503, 504), f'{kind}: {status or "no answer"}'
    return True
