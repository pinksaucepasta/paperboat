"""G-16: pb preview publishes a local port; Ctrl+C takes the URL down; pb preview list agrees."""
import re
import secrets
import shlex
from collections import Counter

from e2e.core import platforms as P
from e2e.core.meta import golden
from e2e.fixtures import product_checks
from e2e.suites.golden import common, lifecycle

SERVE_BOUND = 120  # publication plus the public name reaching an edge
ACCESS_BOUND = 120  # the daemon learns the machine's open ports and the names route
STOP_BOUND = 60    # the owner lease is released within 2 s; the edge stops serving soon after
DOMAIN_BOUND = 180  # one domain change: provision local trust, restart the host child, wait ready
RETIRE_BOUND = 60  # an orderly daemon stop retires its loopback aliases and their pf states
GATEWAY_IP = '127.100.0.1'  # splitdns.BrowserGatewayIP: the loopback address every local domain listens on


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
                 'cleanup restores the domain found',
                 'on Windows, `domain set` puts the new domain\'s root in the LocalMachine ROOT store exactly once and keeps '
                 'the default root and every foreign root; `domain reset` removes the test root and leaves the default '
                 'root present as found, foreign roots untouched',
                 'on macOS, stopping the daemon retires its loopback aliases: they leave lo0, their pf states are killed, '
                 'the retired address cannot be bound and no wildcard listener can be reached through it; '
                 '`pb daemon start` brings the aliases back'],
        timeout=1800, needs=['account', 'devices:1'],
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

    if machine.platform == P.MACOS:
        macos_retire(t, machine, account)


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


# --- the Windows LocalMachine ROOT store across a domain change ---
# `domain set` runs ConfigureBrowserDomain through the elevation bridge and installs the new domain's root
# (addWindowsRootToStore); the default domain's root stays because it is still approved for other owners
# (applyBrowserDomainTrust). `domain reset` reinstalls the default root (a no-op when already present) and
# removes the test root (removeWindowsRootFromStore). These judges read the store before/after and name
# exactly that: one new Paperboat root, present once; retained roots unchanged; foreign roots untouched.

PAPERBOAT_ROOT_CN = 'Paperboat Local Root CA'  # splitdns CA template subject (cli/internal/splitdns/ca.go)
WIN_ROOTS_SCRIPT = ('Get-ChildItem -Path Cert:\\LocalMachine\\Root | '
                    'ForEach-Object { "$($_.Thumbprint)`t$($_.Subject)" }')


def parse_win_roots(text):
    """One store listing line per certificate: '<thumbprint>\\t<subject>'. Order and duplicates are kept:
    a root installed twice would list twice, which is exactly what the judges count."""
    roots = []
    for line in (text or '').splitlines():
        thumbprint, sep, subject = line.partition('\t')
        if sep and thumbprint.strip():
            roots.append((thumbprint.strip().upper(), subject.strip()))
    return roots


def _win_paperboat(roots):
    return [tp for tp, subject in roots if PAPERBOAT_ROOT_CN in subject]


def _win_foreign(roots):
    return {tp for tp, subject in roots if PAPERBOAT_ROOT_CN not in subject}


def win_added_paperboat(before, current):
    """Thumbprints of Paperboat roots in `current` that `before` did not have, subject still Paperboat."""
    known = {tp for tp, _ in before}
    subject_of = {}
    for tp, subject in current:
        subject_of.setdefault(tp, subject)
    return sorted(tp for tp in {tp for tp, _ in current} - known
                  if PAPERBOAT_ROOT_CN in subject_of.get(tp, ''))


def win_set_store_problems(before, current):
    problems = []
    before_counts, current_counts = Counter(tp for tp, _ in before), Counter(tp for tp, _ in current)
    if _win_foreign(before) != _win_foreign(current):
        problems.append(f'foreign roots changed on domain set: +{sorted(_win_foreign(current) - _win_foreign(before))} '
                        f'-{sorted(_win_foreign(before) - _win_foreign(current))}')
    added = win_added_paperboat(before, current)
    if len(added) != 1:
        problems.append(f'want exactly one new Paperboat root after domain set, found {len(added)}: {added}')
    elif current_counts[added[0]] != 1:
        problems.append(f'the new Paperboat root {added[0]} is in the store {current_counts[added[0]]} times, want once')
    for tp in sorted(set(_win_paperboat(before)) - set(current_counts)):
        problems.append(f'the existing Paperboat root {tp} left the store on domain set (the default domain stays approved)')
    return problems


def win_reset_store_problems(before, current, new_tp):
    problems = []
    before_counts, current_counts = Counter(tp for tp, _ in before), Counter(tp for tp, _ in current)
    if new_tp and current_counts.get(new_tp):
        problems.append(f'the test domain root {new_tp} is still in the LocalMachine ROOT store after reset')
    if _win_foreign(before) != _win_foreign(current):
        problems.append(f'foreign roots changed on domain reset: +{sorted(_win_foreign(current) - _win_foreign(before))} '
                        f'-{sorted(_win_foreign(before) - _win_foreign(current))}')
    retained, present = set(_win_paperboat(before)), set(_win_paperboat(current))
    if retained:
        if present != retained:
            problems.append(f'the Paperboat roots after reset {sorted(present)} are not the ones found {sorted(retained)}')
        for tp in sorted(retained):
            if current_counts[tp] != before_counts[tp]:
                problems.append(f'the retained Paperboat root {tp} is in the store {current_counts[tp]} times, '
                                f'found {before_counts[tp]} before the change')
    else:
        # No Paperboat root was found: reset installs the default root, so at most that one may appear.
        extras = present - {new_tp}
        if len(extras) > 1:
            problems.append(f'more than one Paperboat root appeared on reset: {sorted(extras)}')
    return problems


def _win_roots(machine):
    return parse_win_roots(machine.sh(WIN_ROOTS_SCRIPT, timeout=120).ok().stdout)


def allow_trust_without_dialog(t, machine):
    """macOS: each domain's new root asks for approval in a dialog at the Mac's screen, which nobody here can answer.
    Stand in for the person there as G-27 does: the admin trust right is allow for this cell, restored as found."""
    saved = machine.path(machine.workdir, 'g16-trust-settings.admin.plist')
    machine.sh(f'sudo -n security authorizationdb read com.apple.trust-settings.admin > {shlex.quote(saved)}',
               timeout=60).ok()

    def restore_right():
        if machine.exists(saved):
            machine.sh(f'sudo -n security authorizationdb write com.apple.trust-settings.admin < {shlex.quote(saved)}',
                       timeout=60).ok()
            machine.sh(f'rm -f {shlex.quote(saved)}', timeout=60).ok()
    # registered before the right is weakened, so it is restored on every exit path (after the domain restore,
    # which cleanup runs first as it is registered later)
    t.cleanup(restore_right, 'restore the trust-settings.admin rule as found')
    machine.sh('sudo -n security authorizationdb write com.apple.trust-settings.admin allow', timeout=60).ok()


def local_access_domain_change(t, machine, port, body):
    """`pb config local-access domain set` to a test domain, trusted HTTPS under it, then `domain reset`.

    The domain found on entry is restored by cleanup on every exit (and by the reset in the main flow when it
    is the default); each step is independent so a failure still reaches the reset and the cleanup."""
    as_found = _show_domain(t, machine)
    t.check(as_found, 'pb config local-access show names no domain before the change')
    if machine.platform == P.MACOS:
        allow_trust_without_dialog(t, machine)
    t.note('local_access_domain_as_found', as_found)

    def restore():
        if _show_domain(t, machine) != as_found:
            common.pb_json(t, machine, 'config', 'local-access', 'domain', 'set', as_found,
                           '--json', timeout=DOMAIN_BOUND)
    t.cleanup(restore, f'restore the local access domain found ({as_found})')

    # A domain no earlier cell has used, so its root cannot already be in the store: the new root after the
    # set is then identifiable by difference, and a leftover from a reused host cannot mask a missing install.
    test_domain = 'g16dom' + secrets.token_hex(6) + '.example.test'
    t.note('local_access_test_domain', test_domain)
    windows = machine.is_windows
    before_roots = _win_roots(machine) if windows else []
    if windows:
        t.note('win_roots_found', f'{len(before_roots)} certificates, '
                                   f'{len(_win_paperboat(before_roots))} of them Paperboat roots')
    store_state = {}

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
            applied = common.pb_json(t, machine, 'config', 'local-access', 'domain', 'set', test_domain,
                                     '--json', timeout=DOMAIN_BOUND)
            t.equal(applied.get('domain'), test_domain, 'the domain the set applied')
        t.equal(_show_domain(t, machine), test_domain, 'pb config local-access show after the set')

    if windows:
        with t.step('Windows: domain set installs the new root once, keeps the default root, foreign roots untouched',
                    independent=True):
            def store_after_set():
                current = _win_roots(machine)
                added = win_added_paperboat(before_roots, current)
                if len(added) == 1:
                    store_state['new_tp'] = added[0]
                problems = win_set_store_problems(before_roots, current)
                assert not problems, '; '.join(problems)
                return True
            t.wait_until(store_after_set, RETIRE_BOUND, 'the new domain root exactly once in the LocalMachine ROOT store',
                         interval=5)
            t.note('win_new_root_thumbprint', store_state.get('new_tp', ''))

    with t.step('trusted HTTPS under the new domain serves the origin and the styled machine page', independent=True):
        host = f'{port}.{machine.name}.{test_domain}'
        t.wait_until(trusted(host, serves_body(host)), ACCESS_BOUND, f'trusted HTTPS https://{host}/', interval=5)
        page = f'{machine.name}.{test_domain}'
        t.wait_until(trusted(page, lambda status, html: product_checks.access_page_problems(
            status, html, 'machine', test_domain, machine.name, port)),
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

    if windows:
        with t.step('Windows: domain reset removes the test root, the default root stays as found, foreign roots untouched',
                    independent=True):
            def store_after_reset():
                problems = win_reset_store_problems(before_roots, _win_roots(machine), store_state.get('new_tp', ''))
                assert not problems, '; '.join(problems)
                return True
            t.wait_until(store_after_reset, RETIRE_BOUND, 'the test domain root gone from the LocalMachine ROOT store',
                         interval=5)


# --- macOS: stopping the daemon retires its loopback aliases (darwinRetireAddress) ---
# An orderly stop closes the daemon's guard connection, so the guard releases its leases and applies the
# remaining (empty) policy: pfctl -k kills each retired address's states and the lo0 alias is removed.
# A wildcard listener must not be able to take the retired address afterwards, and `pb daemon start`
# brings the aliases back.

HOLDER_SCRIPT = """import socket, sys, time
s = socket.socket()
s.settimeout(15)
s.connect((sys.argv[1], 443))
with open(sys.argv[2], 'w') as f:
    f.write(str(s.getsockname()[1]))
time.sleep(900)
"""

WILDCARD_SCRIPT = """import socket, sys
retired = sys.argv[1]
s = socket.socket()
try:
    s.bind((retired, 0))
except OSError as e:
    print(f'bind to the retired address refused ({e.errno})')
else:
    print(f'bind to the retired address {retired} succeeded')
    sys.exit(1)
s.close()
w = socket.socket()
w.bind(('0.0.0.0', 0))
w.listen(1)
c = socket.socket()
c.settimeout(3)
try:
    c.connect((retired, w.getsockname()[1]))
except OSError as e:
    print(f'a wildcard listener cannot be reached at the retired address ({e.errno})')
else:
    print(f'a wildcard listener was reachable at the retired address {retired}')
    sys.exit(1)
print('the retired address cannot be taken')
"""


def parse_lo0_inet(text):
    """Every IPv4 address configured on lo0, in listing order."""
    return re.findall(r'(?m)^[ \t]*inet (\d{1,3}(?:\.\d{1,3}){3})\b', text or '')


def _lo0_aliases(machine):
    out = machine.sh('/sbin/ifconfig lo0', timeout=60).ok().stdout
    return [addr for addr in parse_lo0_inet(out) if addr.startswith('127.100.')]


def _pf_states(machine):
    return machine.sh('sudo -n /sbin/pfctl -s states', timeout=60)


def _pf_state_problems(machine, aliases):
    got = _pf_states(machine)
    if got.code:
        info = machine.sh('sudo -n /sbin/pfctl -s info', timeout=60)
        if 'Status: Disabled' in info.stdout:
            return []  # pf itself is off: no state can exist or carry traffic
        return [f'pfctl -s states exited {got.code}: {(got.stderr or got.stdout)[-300:]!r}']
    hits = [line.strip()[:160] for line in got.stdout.splitlines()
            if line.strip() and any(addr in line for addr in aliases)]
    return [f'pf states still name a retired address: {hits}'] if hits else []


def macos_retire(t, machine, account):
    directory = machine.sh('mktemp -d ' + shlex.quote(machine.workdir + '/retire.XXXXXX'),
                           timeout=60).ok().stdout.strip()
    machine.write(directory + '/holder.py', HOLDER_SCRIPT.encode())
    holder_pid = directory + '/holder.pid'
    holder_port = directory + '/holder.port'
    state = {}

    def kill_holder():
        machine.sh(f'p=$(cat {shlex.quote(holder_pid)} 2>/dev/null); rm -f {shlex.quote(holder_pid)}; '
                   f'[ -n "$p" ] && kill "$p" 2>/dev/null; true', timeout=60)

    def restart():
        try:
            kill_holder()
        except Exception:
            pass
        try:
            machine.pb('daemon', 'start', timeout=300)
        except Exception:
            pass

    with t.step('a held connection to the gateway leaves a pf state on its alias', independent=True):
        machine.sh(f'cd {shlex.quote(directory)} && (nohup python3 holder.py {GATEWAY_IP} {shlex.quote(holder_port)} '
                   f'>holder.log 2>&1 </dev/null & echo $! >holder.pid)', timeout=60).ok()
        t.cleanup(restart, 'kill the held connection and start the daemon again')

        def held():
            got = machine.sh(f'cat {shlex.quote(holder_port)} 2>/dev/null', timeout=30)
            port = got.stdout.strip()
            assert port.isdigit(), f'the held connection has not reported its port: {got.output[-300:]!r}'
            state['holder_port'] = port
            states = _pf_states(machine)
            assert states.code == 0, f'pfctl -s states exited {states.code}: {(states.stderr or states.stdout)[-300:]!r}'
            assert any(GATEWAY_IP in line and f':{port}' in line for line in states.stdout.splitlines()), \
                f'no pf state for the held connection (port {port}) yet'
            return True
        t.wait_until(held, 30, 'a pf state for the held gateway connection', interval=2)
        aliases = _lo0_aliases(machine)
        t.check(GATEWAY_IP in aliases, f'the gateway alias {GATEWAY_IP} is not on lo0 before the stop: {aliases}')
        state['aliases'] = aliases
        t.note('macos_lo0_aliases_before_stop', ', '.join(aliases))

    aliases = state.get('aliases') or [GATEWAY_IP]

    with t.step('stopping the daemon retires the aliases on lo0 and kills their pf states', independent=True):
        machine.daemon_stop()

        def retired():
            problems = []
            left = [addr for addr in aliases if addr in _lo0_aliases(machine)]
            if left:
                problems.append(f'aliases still on lo0 after the stop: {left}')
            problems += _pf_state_problems(machine, aliases)
            assert not problems, '; '.join(problems)
            return True
        t.wait_until(retired, RETIRE_BOUND, 'the retired aliases to leave lo0 and their pf states to be killed',
                     interval=3)

    with t.step('the retired address cannot be bound, and a wildcard listener cannot be reached through it',
                independent=True):
        got = machine.sh(f'python3 -c {shlex.quote(WILDCARD_SCRIPT)} {GATEWAY_IP}', timeout=60)
        t.check(got.code == 0 and 'the retired address cannot be taken' in got.stdout,
                f'wildcard probe answered {got.code}: {(got.stdout + got.stderr)[-400:]!r}')

    with t.step('pb daemon start brings the machine back Online with its aliases restored', independent=True):
        started = machine.pb('daemon', 'start', timeout=300)
        problems = product_checks.daemon_start_problems(started.code, started.output, already=False)
        t.check(not problems, '; '.join(problems))
        lifecycle.wait_online(t, account, machine.name)

        def restored():
            back = _lo0_aliases(machine)
            assert GATEWAY_IP in back, f'the gateway alias {GATEWAY_IP} is not back on lo0: {back}'
            return True
        t.wait_until(restored, ACCESS_BOUND, 'the gateway alias to return to lo0 after pb daemon start', interval=5)

    kill_holder()
