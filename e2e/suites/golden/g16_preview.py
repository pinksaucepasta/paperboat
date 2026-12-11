"""G-16: pb preview publishes a local port; Ctrl+C takes the URL down; pb preview list agrees."""
from e2e.core import platforms as P
from e2e.core.meta import golden
from e2e.fixtures import product_checks
from e2e.suites.golden import common

SERVE_BOUND = 120  # publication plus the public name reaching an edge
ACCESS_BOUND = 120  # the daemon learns the machine's open ports and the names route
STOP_BOUND = 60    # the owner lease is released within 2 s; the edge stops serving soon after
DOMAIN_BOUND = 180  # one domain change: provision local trust, restart the host child, wait ready
TEST_DOMAIN = 'local.example.test'  # the product's configured test domain (the splitdns test domain); nothing real resolves it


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
                 'dropdown, the machine page lists the served port',
                 '`pb config local-access domain set <test domain>` applies it and trusted HTTPS (the OS store, no -k) to '
                 '<port>.<machine>.<test domain> serves the origin body, and the machine page under the test domain is styled',
                 '`pb config local-access domain reset` restores the default domain and trusted HTTPS under it serves again; '
                 'cleanup restores the domain found'],
        timeout=1200, needs=['account', 'devices:1'],
        breaks={'origin-down': 'the local server is stopped before the public URL is fetched',
                'domain-not-set': 'the new local access domain is never applied, so no trust or route exists for its names'})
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
        # the typed step stopped the origin; the local-access steps below serve the body through it again
        port = machine.serve_http(body)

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

    local_access_domain_change(t, machine, port, body)


# --- changing the local access domain (added for G-16; kept apart from the preview steps above) ---

def _show_domain(t, machine):
    return common.pb_json(t, machine, 'config', 'local-access', 'show', '--json', timeout=60).get('domain', '')


def _trusted_get(machine, host):
    """curl on the machine against https://host/, verifying TLS with the OS trust store (no -k: on Linux the
    system bundle, on macOS the system keychain curl reads, on Windows curl.exe/Schannel). The name itself does
    not resolve for a configured test domain, so it is resolved to the local gateway address the product
    listens on for every local domain (127.100.0.1:443, cli/internal/splitdns BrowserGatewayIP); the SNI and
    certificate name stay the host under test, so a leaf for the old domain cannot pass."""
    curl = 'curl.exe' if machine.is_windows else 'curl'
    got = machine.sh(f"{curl} -sS --noproxy '*' --max-time 30 --resolve {host}:443:127.100.0.1 "
                     f'-w "\\n%{{http_code}}" https://{host}/', timeout=60)
    html, _, status = got.stdout.rpartition('\n')
    return got, int(status) if status.strip().isdigit() else 0, html


def local_access_domain_change(t, machine, port, body):
    """`pb config local-access domain set` to a test domain, trusted HTTPS under it, then `domain reset`.

    The domain found on entry is restored by cleanup on every exit (and by the reset in the main flow when it
    is the default); each step is independent so a failure still reaches the reset and the cleanup."""
    as_found = _show_domain(t, machine)
    t.check(as_found, 'pb config local-access show names no domain before the change')
    t.note('local_access_domain_as_found', as_found)

    def restore():
        if _show_domain(t, machine) != as_found:
            common.pb_json(t, machine, 'config', 'local-access', 'domain', 'set', as_found,
                           '--json', timeout=DOMAIN_BOUND)
    t.cleanup(restore, f'restore the local access domain found ({as_found})')

    def trusted(host, judge):
        def probe():
            got, status, html = _trusted_get(machine, host)
            problems = [f'curl exit {got.code}: {(got.stderr or got.stdout)[-400:]!r}'] if got.code else []
            problems += judge(status, html)
            assert not problems, '; '.join(problems)
            return True
        return probe

    def serves_body(host):
        return lambda status, html: [] if status == 200 and html.strip() == body else \
            [f'https://{host}/ answered {status} with {html.strip()[:200]!r}, want the origin body']

    with t.step('pb config local-access domain set applies a new test domain', independent=True):
        if not t.broken('domain-not-set'):
            applied = common.pb_json(t, machine, 'config', 'local-access', 'domain', 'set', TEST_DOMAIN,
                                     '--json', timeout=DOMAIN_BOUND)
            t.equal(applied.get('domain'), TEST_DOMAIN, 'the domain the set applied')
        t.equal(_show_domain(t, machine), TEST_DOMAIN, 'pb config local-access show after the set')

    with t.step('trusted HTTPS under the new domain serves the origin and the styled machine page', independent=True):
        host = f'{port}.{machine.name}.{TEST_DOMAIN}'
        t.wait_until(trusted(host, serves_body(host)), ACCESS_BOUND, f'trusted HTTPS https://{host}/', interval=5)
        page = f'{machine.name}.{TEST_DOMAIN}'
        t.wait_until(trusted(page, lambda status, html: product_checks.access_page_problems(
            status, html, 'machine', TEST_DOMAIN, machine.name, port)),
            ACCESS_BOUND, f'the machine page https://{page}/ under the new domain', interval=5)

    with t.step('pb config local-access domain reset restores the default and trusted HTTPS works again', independent=True):
        reset = common.pb_json(t, machine, 'config', 'local-access', 'domain', 'reset',
                               '--json', timeout=DOMAIN_BOUND)
        t.check(reset.get('domain'), f'pb config local-access domain reset named no domain: {reset!r}')
        default = reset['domain']
        t.equal(default, as_found, 'the domain reset restored, against the domain found before the change')
        t.equal(_show_domain(t, machine), default, 'pb config local-access show after the reset')
        t.note('local_access_domain_default', default)
        host = f'{port}.{machine.name}.{default}'
        t.wait_until(trusted(host, serves_body(host)), ACCESS_BOUND,
                     f'trusted HTTPS https://{host}/ after the reset', interval=5)
