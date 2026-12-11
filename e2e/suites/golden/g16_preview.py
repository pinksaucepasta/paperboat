"""G-16: pb preview publishes a local port; Ctrl+C takes the URL down; pb preview list agrees."""
from e2e.core import platforms as P
from e2e.core.meta import golden
from e2e.fixtures import product_checks
from e2e.suites.golden import common

SERVE_BOUND = 120  # publication plus the public name reaching an edge
ACCESS_BOUND = 120  # the daemon learns the machine's open ports and the names route
STOP_BOUND = 60    # the owner lease is released within 2 s; the edge stops serving soon after


def leases(t, machine):
    return common.pb_json(t, machine, 'preview', 'list', '--json', timeout=60).get('items') or []


@golden('G-16', title='pb preview: public URL serves, Ctrl+C stops it, list agrees', platforms=P.HOSTS,
        asserts=['`pb preview <port>` prints a public https URL that returns the local server body',
                 '`pb preview list` shows exactly that preview as ready',
                 'after Ctrl+C the URL stops serving the body within 60 s',
                 '`pb preview list` no longer shows it as active',
                 'with the local app stopped, the public URL answers 502 `origin_refused` naming the dead app, '
                 'never the body: a typed answer, not an untyped server fault',
                 'the local access pages of the machine load: the bare local domain and <machine>.<local domain> are the '
                 'styled Paperboat pages (brand lockup, Local access tag), the bare page lists the machine in its '
                 'dropdown, the machine page lists the served port'],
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

    if not t.broken('origin-down'):
        with t.step('the local app stopped: the public URL answers the typed origin page, never the body'):
            machine.stop_http(port)
            t.wait_until(common.typed(url + '/', 502, 'origin_refused', 'Nothing is listening'), 60,
                         f'{url} to answer origin_refused with the app stopped', interval=2)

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

    with t.step('the local access pages: bare domain and machine page, styled, listing the machine and its port', independent=True):
        domain = common.pb_json(t, machine, 'config', 'local-access', 'show', '--json', timeout=60).get('domain', '')
        t.check(domain, 'pb config local-access show names no local access domain')
        curl = 'curl.exe' if machine.is_windows else 'curl'

        def page(host):
            got = machine.sh(f'{curl} -sk --max-time 30 -w "\\n%{{http_code}}" https://{host}/', timeout=60)
            html, _, status = got.stdout.rpartition('\n')
            return int(status) if status.strip().isdigit() else 0, html

        def judged(kind, host, port=None):
            def probe():
                status, html = page(host)
                problems = product_checks.access_page_problems(status, html, kind, domain, machine.name, port)
                assert not problems, '; '.join(problems)
                return True
            t.wait_until(probe, ACCESS_BOUND, f'the {kind} local access page https://{host}/', interval=5)
        judged('root', domain)
        judged('machine', f'{machine.name}.{domain}', port)
