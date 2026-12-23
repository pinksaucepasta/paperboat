"""G-17: pb tunnel create serves a public URL; status and list agree; deleting it ends serving."""
from e2e.core import platforms as P
from e2e.core.meta import golden
from e2e.suites.golden import common, lifecycle

SERVE_BOUND = 120
STOP_BOUND = 60


def confirmed(t, machine, *args):
    """pb destructive commands take --yes when they cannot ask on a terminal."""
    return common.pb_json(t, machine, *args, '--yes', '--json', timeout=150)


@golden('G-17', title='pb tunnel create: public URL serves, status/list agree, stop ends it', platforms=P.HOSTS,
        asserts=['`pb tunnel create <name> --port <p> --wait` returns a stable public URL that returns the local body',
                 '`pb tunnel status` is ready and `pb tunnel list` holds the tunnel',
                 'after deleting the tunnel the URL stops serving and it leaves the list',
                 'with the machine stopped, the tunnel URL answers 502 `upstream_unavailable`; with the local app '
                 'stopped, 502 `origin_refused`: typed answers, never the body'],
        timeout=900, needs=['account', 'devices:1'],
        breaks={'origin-down': 'the local server is stopped before the public URL is fetched'})
def run(t):
    account = t.account()
    machine = common.single(t, account)
    body = f'PB_TUNNEL_{t.unique("body")}'
    with t.setup('a local web server on the machine'):
        port = machine.serve_http(body)
    name = t.unique('tun')

    with t.step('pb tunnel create'):
        created = common.pb_json(t, machine, 'tunnel', 'create', name, '--port', str(port), '--ttl', '30m',
                                 '--wait', '--timeout', '90s', '--json', timeout=150)
        identity = created['tunnel']['id']
        url = created['tunnel']['stable_endpoint'].rstrip('/')
        t.note('tunnel_url', url)
        live = [identity]
        t.cleanup(lambda: live and confirmed(t, machine, 'tunnel', 'delete', live[0]), f'tunnel {identity}')
        common.access_key(t, machine, 'tunnel', identity, url)

    if t.broken('origin-down'):
        machine.stop_http(port)

    with t.step('the public URL returns the local body'):
        t.wait_until(common.serves(url + '/', body), SERVE_BOUND, f'{url} to return the origin body', interval=3)

    with t.step('pb tunnel status and list agree'):
        status = common.pb_json(t, machine, 'tunnel', 'status', identity, '--json', timeout=90)
        t.equal(status.get('resource_id'), identity, 'status resource id')
        t.equal(status.get('overall_code'), 'ready', 'status overall_code')
        page = common.pb_json(t, machine, 'tunnel', 'list', '--json', timeout=90)
        t.check(identity in [item.get('id') for item in page.get('items') or []], 'pb tunnel list does not hold the tunnel')

    if not t.broken('origin-down'):
        with t.step('the machine stopped: the tunnel URL answers the typed unavailable page, never the body'):
            machine.daemon_stop()
            try:
                t.wait_until(common.typed(url + '/', 502, 'upstream_unavailable', 'could not reach the app'), 120,
                             f'{url} to answer upstream_unavailable with the machine stopped', interval=2)
            finally:
                machine.daemon_start()
            lifecycle.wait_online(t, account, machine.name)
            t.wait_until(common.serves(url + '/', body), SERVE_BOUND, f'{url} to serve again after the restart',
                         interval=3)

        with t.step('the local app stopped: the tunnel URL answers the typed origin page, never the body'):
            machine.stop_http(port)
            t.wait_until(common.typed(url + '/', 502, 'origin_refused', 'Nothing is listening'), 60,
                         f'{url} to answer origin_refused with the app stopped', interval=2)

    with t.step('stopping the tunnel ends it'):
        confirmed(t, machine, 'tunnel', 'delete', identity)
        live.clear()
        t.wait_until(common.gone(url + '/', body), STOP_BOUND, f'{url} to stop serving after delete', interval=3)

        def unlisted():
            page = common.pb_json(t, machine, 'tunnel', 'list', '--json', timeout=90)
            assert identity not in [item.get('id') for item in page.get('items') or []], 'still listed'
            return True
        t.wait_until(unlisted, 60, 'the deleted tunnel to leave pb tunnel list', interval=3)
