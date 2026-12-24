"""G-18: a Free account's public temporary and lasting tunnel addresses opened in a browser, signed out and as the owner."""
from e2e.core import platforms as P
from e2e.core.meta import golden
from e2e.suites.golden import common

SERVE_BOUND = 120  # publication plus the public name reaching an edge
ENGINES = ('chromium', 'webkit')


def confirmed(t, machine, *args):
    """pb destructive commands take --yes when they cannot ask on a terminal."""
    return common.pb_json(t, machine, *args, '--yes', '--json', timeout=150)


@golden('G-18', title='Signed-out visitor of a Free public temporary/tunnel gets sign-in; the owner gets the origin',
        platforms=P.HOSTS,
        asserts=['a temporary tunnel and a tunnel of a Free account publish a public URL from the platform',
                 'a signed-out browser visitor reaches the sign-in page: no 5xx, never the origin body',
                 'the signed-in owner opening the same URL gets the origin with status 200',
                 'both in Chromium and WebKit',
                 'a script is refused without an access key; a key opens the link to it, in the header or in the link, '
                 'until the key is deleted',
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

    with t.step('publish a temporary tunnel and a tunnel'):
        temporary = common.pb_json(t, machine, 'preview', str(port), '--background', '--ttl', '30m', '--json', timeout=180)
        temporary_url = (temporary.get('url') or temporary.get('stable_endpoint') or '').rstrip('/')
        t.check(temporary_url.startswith('https://'), f'pb preview gave no https address: {sorted(temporary)}')
        if temporary.get('id'):
            t.cleanup(lambda: machine.pb('tunnel', 'delete', temporary['id'], timeout=60), 'stop the temporary')
        created = common.pb_json(t, machine, 'tunnel', 'create', t.unique('gate'), '--port', str(port),
                                 '--ttl', '30m', '--wait', '--timeout', '90s', '--json', timeout=150)
        identity = created['tunnel']['id']
        t.cleanup(lambda: confirmed(t, machine, 'tunnel', 'delete', identity), f'tunnel {identity}')
        items = {'temporary tunnel': temporary['id'], 'tunnel': identity}
        urls = {'temporary tunnel': temporary_url + '/', 'tunnel': created['tunnel']['stable_endpoint'].rstrip('/') + '/'}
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
        for kind, url in urls.items():
            with t.step(f'{kind}: a script needs an access key', independent=True):
                _access_key(t, machine, items[kind], url, marker)

        with t.step('the local app stopped: both URLs answer the typed origin page, never the body'):
            machine.stop_http(port)
            for kind, url in urls.items():
                common.access_key(t, machine, items[kind], url)
                t.wait_until(common.typed(url, 502, 'origin_refused', 'Nothing is listening'), 60,
                             f'{kind} {url} to answer origin_refused with the app stopped', interval=2)


def _access_key(t, machine, item, url, marker):
    def answers(expected, target=url, key=None):
        def probe():
            status, _, body = common.fetch(target, key=key)
            assert status == expected and (marker.encode() in body) == (expected == 200), f'GET -> {status} {body[:200]!r}'
            return True
        return probe

    t.wait_until(answers(401, key=''), 10, 'a request without a key to be refused')
    key = common.access_key(t, machine, item, url)
    t.wait_until(answers(200), 30, 'the key in the header to open the link')
    t.wait_until(answers(200, f'{url}?paperboat-access-token={key}', ''), 10, 'the key in the link to open it')
    listed = common.pb_json(t, machine, 'tunnel', 'key', 'list', item, '--json', timeout=90)
    t.check(len(listed['items']) == 1 and listed['items'][0].get('last_used_at') and key not in str(listed),
            'pb tunnel key list does not show one used key without its secret')
    confirmed(t, machine, 'tunnel', 'key', 'delete', item, listed['items'][0]['id'])
    t.wait_until(answers(403), 10, 'the deleted key to be refused')


def _answers(urls):
    """The publication reached an edge: an anonymous request is no longer 'no such host' or a not-yet-routed 404."""
    for kind, url in urls.items():
        status, _, _ = common.fetch(url)
        assert status and status not in (404, 502, 503, 504), f'{kind}: {status or "no answer"}'
    return True
