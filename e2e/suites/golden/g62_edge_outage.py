"""G-62: a public temporary tunnel and a public tunnel keep serving from their last good ingress decisions while
their edge is cut off the control server for 100 s (F21-17), stay served after it returns, and drop only
when each is deleted.

Ported from the deleted device-smoke staging_edge_outage.py to the configured test environment: the edge
is the first release region (deploy/release config, as G-58 reads it) whose deployment reports to the
run's configured API; the cut is tagged DROP rules in that edge container's network namespace only (public
traffic still arrives), with a dead-man timer on the edge host removing them even if this cell dies. The
real server is never stopped; other edges keep taking fresh decisions, and this row runs once per run
(core/plan.py `once`). That the cut was real is proven by the packets the tagged rules dropped (the old
row's heartbeat-age check needs the server's database, which a cell does not read).
"""
import secrets
import shlex
import time
from urllib.parse import urlsplit

from e2e.core import config, platforms as P, verdict as V
from e2e.core.meta import golden
from e2e.fixtures import release_edges as E
from e2e.suites.golden import common
from e2e.suites.golden import g17_tunnel as tunnel_row

OUTAGE_SECONDS = 100   # the cell asks for 90 s or more (the old row's outage)
RECOVERY_SECONDS = 60  # an earlier recovery bug withdrew decisions about 20 s after control returned
DROP_BOUND = 60
SAMPLE_EVERY = 2


def watch(served, urls, seconds, every=SAMPLE_EVERY, clock=time.monotonic, sleep=time.sleep):
    """Sample every URL about every `every` seconds for `seconds`: {url: [samples, [(second, status) of each miss]]}.
    `served(url)` is (status, ok)."""
    seen = {url: [0, []] for url in urls}
    began = clock()
    while True:
        for url in urls:
            status, ok = served(url)
            seen[url][0] += 1
            if not ok:
                seen[url][1].append((round(clock() - began), status))
        if clock() - began >= seconds:
            return seen
        sleep(every)


def served_problems(seen, when):
    """Why a watch does not prove serving: a URL with too few samples, or any miss."""
    problems = []
    for url, (samples, missed) in seen.items():
        if samples < 5 or missed:
            problems.append(f'{url} {when}: {samples - len(missed)} of {samples} answered 200 with the marker'
                            + (f'; first misses (s, status) {missed[:4]}' if missed else ''))
    return problems


def gone_status(url, want=404):
    def probe():
        status, _, _ = common.fetch(url)
        assert status == want, f'GET -> {status}, want {want}'
        return True
    return probe


@golden('G-62', title='Edge cut off the control server: temporary and lasting tunnel serve last-good decisions, drop only on delete',
        platforms=(P.LINUX,),
        asserts=['a release-region edge reporting to the configured API is found, and only it is cut (tagged DROP rules '
                 'in its container\'s network namespace, lifted by this cell or by the edge host\'s dead-man timer)',
                 'for 100 s with the control server unreachable, the temporary tunnel and the tunnel answer 200 with the origin '
                 'marker on every sample, and the cut\'s own rules drop packets (the cut was real)',
                 'for 60 s after the control connection returns, both still answer 200 with the marker on every sample',
                 'deleting the temporary tunnel settles it on 404 within 60 s while the tunnel keeps serving; deleting the tunnel '
                 'settles it on 404 too'],
        timeout=1800, needs=['account', 'devices:1'],
        breaks={'edge-not-cut': 'the DROP rules name a TEST-NET address instead of the control server, so the edge is '
                                'never cut and the packets-dropped check fails'},
        proof_pending='not run live yet: cuts one configured-environment edge off control for 100 s; coordinator runs it')
def run(t):
    account = t.account()
    machine = t.machine(account, 'host')  # claimed first: the host budget walks this body with no processes allowed
    with t.setup('the configured test environment\'s edges'):
        api = config.api_url()
        found = E.edges(E.release_config())
        here = sorted(E.serving(api, found), key=lambda edge: edge.region)
        if not here:
            raise V.SetupError('no release-region edge reports to the configured API '
                               f'({urlsplit(api).hostname}): regions found: {", ".join(e.region for e in found)}')
        edge = here[0]
        t.note('edge_region', edge.region)
        t.note('edges_reporting_to_api', len(here))
    marker = f'PB_G62_{t.unique("body")}'
    urls = {}
    live = {'temporary': [], 'tunnel': []}
    t.cleanup(lambda: live['temporary'] and machine.pb('tunnel', 'delete', live['temporary'][0], timeout=90),
              'delete the temporary')
    t.cleanup(lambda: live['tunnel'] and tunnel_row.confirmed(t, machine, 'tunnel', 'delete', live['tunnel'][0]),
              'delete the tunnel')
    with t.setup('a local web server on the machine'):
        port = machine.serve_http(marker)
    with t.step('a temporary tunnel and a public tunnel serve'):
        temporary = common.pb_json(t, machine, 'preview', str(port), '--background', '--ttl', '30m', '--json', timeout=180)
        live['temporary'].append(temporary['id'])
        urls['temporary'] = (temporary.get('url') or temporary.get('stable_endpoint') or '').rstrip('/') + '/'
        t.check(urls['temporary'].startswith('https://'), f'pb preview gave no https address: {sorted(temporary)}')
        created = common.pb_json(t, machine, 'tunnel', 'create', t.unique('g62tun'), '--port', str(port),
                                 '--ttl', '1h', '--wait', '--timeout', '90s', '--json', timeout=180)
        live['tunnel'].append(created['tunnel']['id'])
        urls['tunnel'] = created['tunnel']['stable_endpoint'].rstrip('/') + '/'
        for kind, url in urls.items():
            common.access_key(t, machine, kind, live[kind][0], url)
            t.wait_until(common.serves(url, marker), 180, f'the {kind} to serve before the cut', interval=3)
        t.note('public_urls', ' '.join(urls.values()))

    def served(url):
        status, _, body = common.fetch(url)
        return status, status == 200 and marker.encode() in body

    tag = 'g62cut-' + secrets.token_hex(4)
    undo = []

    def lift():
        if undo:
            E.lift_cut(edge, undo[0])
            undo.clear()

    with t.setup(f'the {edge.region} edge cut'):
        parsed = urlsplit(api)
        code, out = E.remote(edge.host, f"getent ahostsv4 {shlex.quote(parsed.hostname or '')} | awk '{{print $1}}' | head -1", 30)
        address = out.split()[0] if code == 0 and out.split() else ''
        if not address:
            raise V.SetupError(f'the control server name does not resolve on the {edge.region} edge host')
        if t.broken('edge-not-cut'):
            address = '192.0.2.1'  # TEST-NET-1 (RFC 5737): the edge never sends there, so nothing is cut
            t.note('edge_cut_sabotage', 'address replaced with a TEST-NET address')
        netns = E.netns_of(edge)
        if not netns:
            raise V.SetupError(f'the {edge.region} edge container is not running')
        if 'DROP' in E.rules_of(edge, netns):
            raise V.CheckFailed(f'the {edge.region} edge starts with DROP rules someone else\'s: not disturbing it')

    t.cleanup(lift, f'lift the {edge.region} edge cut')
    with t.step(f'the {edge.region} edge is cut off the control server for {OUTAGE_SECONDS} s', independent=True):
        undo.append(E.apply_cut(t, edge, netns, parsed.port or 443, address, tag))
    with t.step('temporary and lasting tunnel keep serving last-good decisions during the outage', independent=True):
        seen = watch(served, list(urls.values()), OUTAGE_SECONDS)
        problems = served_problems(seen, 'during the control outage')
        t.check(not problems, '; '.join(problems))
        packets = E.drop_packets(E.rules_of(edge, netns), tag)
        t.note('edge_cut_packets_dropped', packets)
        t.check(packets > 0, f'no packet was dropped to the control server ({address}): the cut of the '
                             f'{edge.region} edge was not real')
    with t.step('the control connection is restored', independent=True):
        lift()
        t.check(tag not in E.rules_of(edge, netns), f'the {edge.region} edge still carries this run\'s DROP rules')
    with t.step(f'temporary and lasting tunnel serve for {RECOVERY_SECONDS} s after control returns', independent=True):
        seen = watch(served, list(urls.values()), RECOVERY_SECONDS)
        problems = served_problems(seen, 'after the control server is back')
        t.check(not problems, '; '.join(problems))
    with t.step('deleting the temporary tunnel drops it on the edge and leaves the tunnel serving', independent=True):
        common.pb_json(t, machine, 'tunnel', 'delete', live['temporary'][0], '--json', timeout=90)
        live['temporary'].clear()
        t.wait_until(gone_status(urls['temporary']), DROP_BOUND, 'the deleted temporary tunnel to answer 404', interval=2)
        t.wait_until(common.serves(urls['tunnel'], marker), 30, 'the tunnel to keep serving', interval=2)
    with t.step('deleting the tunnel drops it on the edge', independent=True):
        tunnel_row.confirmed(t, machine, 'tunnel', 'delete', live['tunnel'][0])
        live['tunnel'].clear()
        t.wait_until(gone_status(urls['tunnel']), DROP_BOUND, 'the deleted tunnel to answer 404', interval=2)
