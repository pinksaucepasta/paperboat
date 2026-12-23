"""G-63: the edge's idle limit on public TCP, TLS passthrough and private `pb access` streams (F21-37).

Ported from the deleted device-smoke staging_edge_idle.py + idle_streams.py (now e2e/fixtures/idle_streams.py)
to the configured test environment. With the routes' own idle limit at 90 s, one quiet and one busy (a byte
every 10 s) stream on each path: the quiet ones must close 115-130 s after their last byte with a clean EOF
(no reset) — the edge's configured 120 s limit, not the route's 90 s — the busy ones must be alive at 200 s
with every byte echoed, and an HTTPS tunnel on the same edge must answer 200 every 30 s while they are held.

Precondition, guarded before anything is created: every edge reporting to the configured API runs with
public_tcp_idle_timeout of exactly 120 s in its deployment (the edge default is 1 h). Set it on each such
edge's deployment and restart the edge (pbh) for the run, and restore it afterwards; the row refuses
(SETUP-FAIL naming the region and its limit) rather than disturb an edge pair it cannot judge.
"""
import concurrent.futures
import json
import secrets
import shlex
import time
from pathlib import Path
from urllib.parse import urlsplit

from e2e.core import config, platforms as P, verdict as V
from e2e.core.meta import golden
from e2e.fixtures import idle_streams, release_edges as E
from e2e.suites.golden import common
from e2e.suites.golden import g17_tunnel as tunnel_row

LIMIT = 120          # the edge's public_tcp_idle_timeout for this row, s
ROUTE_IDLE = 90      # the TLS route's own idle limit: a quiet stream must outlive it (the edge limit closes it)
CLOSE_MIN, CLOSE_MAX = 115, 130
HOLD = 200           # a busy stream must be alive this long
EVERY = 10           # a busy stream's byte
OPEN_SECONDS = 120   # for a new route to serve
HTTPS_EVERY = 30
FEED = 60            # the sabotage's quiet-stream byte


def judge(result):
    """(ok, detail) of one held stream against the row's rule for it (the old row's judge)."""
    if not result.get('opened'):
        return False, result.get('error', 'no result')
    if result['closed']:
        what = f"{result['closed'].upper() if result['closed'] in ('eof', 'rst') else result['closed']} {result['after']} s after the last byte"
    else:
        what = f"alive after {result['age']} s"
    if result['busy']:
        what += f", {result['echoed']} of {result['sent']} bytes echoed"
        return (result['closed'] is None and result['age'] >= HOLD and result['sent'] >= HOLD // EVERY
                and result['echoed'] == result['sent']), what
    return result['closed'] == 'eof' and CLOSE_MIN <= result['after'] <= CLOSE_MAX, what


def idle_problems(serving_edges):
    """Why the row cannot run on these edges: any whose effective idle limit is not LIMIT."""
    return [f'the {edge.region} edge runs with an idle limit of {edge.idle_seconds:g} s, not {LIMIT} s'
            for edge in serving_edges if edge.idle_seconds != LIMIT]


def parsed_streams(text):
    """The holder's result line out of a run of idle_streams.py on a machine."""
    try:
        streams = json.loads(text.strip().splitlines()[-1])['streams']
        if not isinstance(streams, list):
            raise ValueError('not a list')
        return streams
    except (ValueError, IndexError, KeyError, TypeError, AttributeError):
        raise RuntimeError(f'the stream holder gave no result: {str(text)[-200:]}')


def route_of(items, protocol):
    for route in items or []:
        if route.get('protocol') == protocol:
            return route
    raise V.CheckFailed(f'no {protocol} route in {items}')


def plan_for(streams):
    return {'streams': streams, 'hold': HOLD + 5, 'every': EVERY, 'open': OPEN_SECONDS}


@golden('G-63', title='Edge idle streams: quiet public/TLS/private streams EOF at 115-130 s, busy ones alive at 200 s',
        platforms=(P.LINUX,),
        asserts=['every edge reporting to the configured API runs with a 120 s public TCP idle limit (else the row '
                 'refuses before creating anything)',
                 'the TLS passthrough route carries its own 90 s idle limit, shorter than the edge\'s',
                 'on public TCP, TLS passthrough and private pb access alike, a quiet stream closes with a clean EOF '
                 '115-130 s after its last byte and a busy stream (a byte every 10 s) is alive at 200 s with every '
                 'byte echoed',
                 'an HTTPS tunnel on the edge answers 200 with the marker every 30 s while the streams are held'],
        timeout=2400, needs=['account', 'devices:2'],
        breaks={'quiet-fed': 'the quiet streams are fed one byte every 60 s, so the edge idle limit never fires and '
                             'they are still alive at the end of the hold'},
        proof_pending='not run live yet: needs the configured environment\'s edges at a 120 s idle limit; coordinator runs it')
def run(t):
    account = t.account()
    origin = t.machine(account, 'origin')  # claimed first: the host budget walks this body with no processes allowed
    client = t.machine(account, 'client')
    with t.setup('the configured test environment\'s edges at the 120 s idle limit'):
        found = E.edges(E.release_config())
        here = E.serving(config.api_url(), found)
        if not here:
            raise V.SetupError('no release-region edge reports to the configured API: regions found: '
                               + ', '.join(e.region for e in found))
        problems = idle_problems(here)
        if problems:
            raise V.SetupError('; '.join(problems) + f'. Set public_tcp_idle_timeout to {LIMIT}s in each such '
                               'edge\'s deployment and restart the edge (pbh restart edge), then rerun this row')
        t.note('edges_at_limit', ', '.join(e.region for e in here))
    tag = 'g63-' + t.unique('idle')
    marker = f'PB_G63_{t.unique("marker")}'
    base = 20000 + secrets.randbelow(20000)
    echo_port, tls_port, http_port, access_port = base, base + 1, base + 2, base + 3
    work = origin.path('g63idle')
    source = Path(idle_streams.__file__).read_bytes()

    with t.setup('the origin (echo, TLS echo, HTTP marker) on the origin machine'):
        origin.sh(f'mkdir -p {shlex.quote(work)}', timeout=60).ok()
        origin.write(f'{work}/idle_streams.py', source)
        t.cleanup(lambda: origin.sh(f'rm -rf {shlex.quote(work)}', timeout=60), 'remove the origin workdir')
        pin = origin.sh(f'openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -days 1 '
                        f'-subj /CN={tag}-origin -keyout {work}/tls.key -out {work}/tls.crt 2>/dev/null && '
                        f'openssl x509 -in {work}/tls.crt -outform der | sha256sum', timeout=120).ok().stdout.split()[0]
        started = origin.sh(f'nohup python3 {work}/idle_streams.py origin {work} {echo_port} {tls_port} {http_port} '
                            f'{marker} 1800 >{work}/origin.log 2>&1 & echo $!', timeout=60).ok().stdout
        pid = started.split()[0] if started.split() else ''
        t.check(pid.isdigit(), f'the origin did not start: {started[-200:]}')
        t.cleanup(lambda: origin.sh(f'kill {pid} 2>/dev/null; true', timeout=60), 'stop the origin (by its pid)')
        origin.sh('python3 -c ' + shlex.quote(
            'import socket,sys,time\nfor p in map(int,sys.argv[1:]):\n for n in range(50):\n'
            '  try: socket.create_connection(("127.0.0.1",p),1).close(); break\n'
            '  except OSError: time.sleep(0.2)\n else: sys.exit("origin port %d is not listening" % p)')
            + f' {echo_port} {tls_port} {http_port}', timeout=60).ok()
        t.note('origin_pin', pin[:12])

    names = {'web': f'{tag}-web', 'tcp': f'{tag}-tcp', 'priv': f'{tag}-priv'}
    live = []
    for name in names.values():
        t.cleanup(lambda name=name: name in live and tunnel_row.confirmed(t, origin, 'tunnel', 'delete', name),
                  f'tunnel {name}')
    made = {}
    with t.step('the web, public TCP and private tunnels are created'):
        for kind, extra in (('web', ['--port', str(http_port)]),
                            ('tcp', ['--from', f'tcp://127.0.0.1:{echo_port}']),
                            ('priv', ['--port', str(http_port), '--private'])):
            live.append(names[kind])
            made[kind] = common.pb_json(t, origin, 'tunnel', 'create', names[kind], *extra,
                                        '--ttl', '1h', '--wait', '--timeout', '90s', '--json', timeout=180)
        common.pb_json(t, origin, 'tunnel', 'route', 'add', names['tcp'], '--name', 'pass', '--protocol', 'tls',
                       '--to', f'tcp://127.0.0.1:{tls_port}', '--idle-timeout', f'{ROUTE_IDLE}s',
                       '--wait', '--timeout', '90s', '--json', timeout=180)
        common.pb_json(t, origin, 'tunnel', 'route', 'add', names['priv'], '--name', 'echo', '--protocol', 'tcp_private',
                       '--to', f'tcp://127.0.0.1:{echo_port}', '--wait', '--timeout', '90s', '--json', timeout=180)

    with t.step(f'the TLS route carries its own {ROUTE_IDLE} s idle limit'):
        items = common.pb_json(t, origin, 'tunnel', 'route', 'list', names['tcp'], '--json', timeout=90).get('items') or []
        routes = {route.get('protocol'): route for route in items}
        t.equal(routes.get('tls', {}).get('idle_timeout_ms'), ROUTE_IDLE * 1000, 'TLS route idle_timeout_ms')
        t.note('route_idle_ms', ', '.join(f'{kind} {route.get("idle_timeout_ms")}'
                                          for kind, route in sorted(routes.items())))
        tcp_port = routes['tcp']['public_tcp_port']
        tcp_host = routes['tcp']['host_match']['hostname']
        tls_host = routes['tls']['host_match']['hostname']
    web_url = made['web']['tunnel']['stable_endpoint'].rstrip('/') + '/'
    https_port = urlsplit(made['web']['tunnel']['stable_endpoint']).port or 443
    with t.step('HTTPS serves before the streams open'):
        common.access_key(t, origin, 'tunnel', names['web'], web_url)
        t.wait_until(common.serves(web_url, marker), 180, 'HTTPS on the edge to serve', interval=3)

    with t.setup('pb access on the client machine'):
        cwork = client.path('g63idle')
        client.sh(f'mkdir -p {shlex.quote(cwork)}', timeout=60).ok()
        client.write(f'{cwork}/idle_streams.py', source)
        t.cleanup(lambda: client.sh(f'rm -rf {shlex.quote(cwork)}', timeout=60), 'remove the client workdir')
        access = client.spawn_pb('access', 'tunnel', names['priv'], '--listen', f'127.0.0.1:{access_port}', '--json')
        t.cleanup(access.kill, 'stop pb access on the client')
        access.expect(r'"listen_address"', 120)

    feed = {'feed': FEED} if t.broken('quiet-fed') else {}

    def spec(name, host, port, busy, **extra):
        return {'name': name, 'host': host, 'port': port, 'busy': busy, **(extra if busy else feed)}

    public = [spec('public TCP quiet', tcp_host, tcp_port, False), spec('public TCP busy', tcp_host, tcp_port, True),
              spec('TLS passthrough quiet', tls_host, https_port, False, sni=tls_host, pin=pin),
              spec('TLS passthrough busy', tls_host, https_port, True, sni=tls_host, pin=pin)]
    private = [spec('private TCP via pb access quiet', '127.0.0.1', access_port, False),
               spec('private TCP via pb access busy', '127.0.0.1', access_port, True)]

    def hold_private():
        done = client.sh(f'python3 {cwork}/idle_streams.py hold {shlex.quote(json.dumps(plan_for(private)))}',
                         timeout=HOLD + OPEN_SECONDS + 180)
        return parsed_streams(done.stdout + done.stderr)

    with t.step(f'streams held {HOLD} s: quiet EOF at {CLOSE_MIN}-{CLOSE_MAX} s, busy alive, HTTPS answering', independent=True):
        seen = []

        def sample():
            status, _, body = common.fetch(web_url)
            seen.append((time.monotonic(), status, status == 200 and marker.encode() in body))

        with concurrent.futures.ThreadPoolExecutor(max_workers=2) as pool:
            futures = [pool.submit(idle_streams.hold_all, plan_for(public)), pool.submit(hold_private)]
            due = time.monotonic()
            while not all(future.done() for future in futures):
                if time.monotonic() >= due:
                    sample()
                    due += HTTPS_EVERY
                time.sleep(1)
            sample()
            results = []
            for future, specs in zip(futures, (public, private)):
                try:
                    results += future.result()
                except Exception as error:  # noqa: BLE001 a holder that failed fails its own streams, never the others'
                    results += [{'name': s['name'], 'busy': s['busy'], 'opened': False,
                                 'error': f'the holder failed: {str(error)[:200]}'} for s in specs]
        for result in results:
            ok, detail = judge(result)
            rule = f'is alive at {HOLD} s' if result['busy'] else f'closes with EOF {CLOSE_MIN}-{CLOSE_MAX} s after its last byte'
            t.check(ok, f'{result["name"]} stream {rule}: {detail}')
        missed = [(round(at - seen[0][0]), status) for at, status, ok in seen if not ok]
        t.check(len(seen) >= HOLD // HTTPS_EVERY + 1 and not missed,
                f'HTTPS answered {len(seen) - len(missed)} of {len(seen)} samples with the marker'
                + (f'; misses (s, status) {missed[:4]}' if missed else ''))
