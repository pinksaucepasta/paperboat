"""G-16: pb preview publishes a local port; Ctrl+C takes the URL down; pb preview list agrees."""
from e2e.core import platforms as P
from e2e.core.meta import golden
from e2e.suites.golden import common

SERVE_BOUND = 120  # publication plus the public name reaching an edge
STOP_BOUND = 60    # the owner lease is released within 2 s; the edge stops serving soon after


def leases(t, machine):
    return common.pb_json(t, machine, 'preview', 'list', '--json', timeout=60).get('items') or []


@golden('G-16', title='pb preview: public URL serves, Ctrl+C stops it, list agrees', platforms=P.HOSTS,
        asserts=['`pb preview <port>` prints a public https URL that returns the local server body',
                 '`pb preview list` shows exactly that preview as ready',
                 'after Ctrl+C the URL stops serving the body within 60 s',
                 '`pb preview list` no longer shows it as active'],
        timeout=900, needs=['account', 'devices:1'],
        breaks={'origin-down': 'the local server is stopped before the public URL is fetched'})
def run(t):
    account = t.account()
    machine = common.single(t, account)
    body = f'PB_PREVIEW_{t.unique("body")}'
    with t.setup('a local web server on the machine'):
        port = machine.serve_http(body)

    with t.step('pb preview prints a public URL'):
        process = machine.spawn_pb('preview', str(port), pty=True)
        url = process.expect(r'https://[A-Za-z0-9.-]+\.[a-z]{2,}(?::\d+)?(?=[/\s\x1b])', 180)[0]
        t.note('preview_url', url)

    if t.broken('origin-down'):
        machine.stop_http(port)

    with t.step('the public URL returns the local body'):
        t.wait_until(common.serves(url + '/', body), SERVE_BOUND, f'{url} to return the origin body', interval=3)

    with t.step('pb preview list shows it ready'):
        mine = [lease for lease in leases(t, machine) if str(lease.get('endpoint', '')).rstrip('/') == url]
        t.equal(len(mine), 1, 'previews with this URL')
        t.equal(mine[0].get('state'), 'ready', 'preview state')
        identity = mine[0]['id']

    with t.step('Ctrl+C ends the preview'):
        process.send('\x03')
        process.wait(60)
        t.wait_until(common.gone(url + '/', body), STOP_BOUND, f'{url} to stop serving after Ctrl+C', interval=3)

    with t.step('pb preview list agrees it ended'):
        def ended():
            still = [lease for lease in leases(t, machine) if lease.get('id') == identity]
            assert not still or still[0].get('state') in ('stopped', 'expired'), f'still listed as {still[0].get("state")}'
            return True
        t.wait_until(ended, 60, 'the stopped preview to leave the active list', interval=3)
