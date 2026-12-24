"""G-32: two regions, EU and US. A machine in each connects both ways, each region is shown where users see regions,
and with one region's node cut off (by the test machines' own firewall, never at the node) relays and edges fail over.

Which hosts are in which region, and which node serves which region, the product does not say, so the run is told:
E2E_G32_EU_HOSTS / E2E_G32_US_HOSTS (golden Linux hosts), E2E_G32_EU_NODE / E2E_G32_US_NODE (each region's node: names
or addresses, comma separated), E2E_G32_US_REGION (its region id) and E2E_G32_EU_REGION (found from `pb relay list`
when there is exactly one other). A wrong entry cannot pass: the homes, the published addresses and the moved home are
all asserted against it."""
import contextlib
import shlex
import time
from typing import NamedTuple

from e2e.core import config, platforms as P, verdict as V
from e2e.core.meta import golden
from e2e.fixtures import devices, netblock
from e2e.suites.golden import common, sshsetup
from e2e.suites.golden.g13_ssh import first_connect, remote_ssh
from e2e.suites.golden.g15_send import arrived, inbox_path, make
from e2e.suites.golden.g17_tunnel import confirmed

HOME_BOUND = 90        # a freshly paired machine has measured the relays and chosen its home
MOVE_BOUND = 90        # home is on another relay, from the moment the old one stops answering
SERVE_BOUND = 120      # a publication reaches the edges and the public name
OBSERVE = 75           # how long tunnel and temporary tunnel must serve with one edge cut off
BACK_BOUND = 90        # the cut-off edge serves again, from the moment it is reachable
RETURN_WATCH = 180     # how long the home relay is watched after the unblock; nothing promises it returns
HOLD = 600             # the longest a connection is held open while a machine's home relay is read
SETTLE = 15            # a home relay just chosen can still change (10 s dwell and a sweep): it must hold this long
PROBE_LIMIT = 480      # the visitor's request loop ends by itself after this
MIN_SAMPLES = 15       # requests per publication that must fall inside the observation
# A machine's path to a peer in pb status: a client's own report (transport_consumers: direct,
# regional_relay) when one exists, else the daemon's selected_path: direct, relay or wss (a relay over WebSocket).
RELAYED = ('relay', 'wss', 'regional_relay')
PATHS = ('direct', *RELAYED)


class Precondition(V.SetupError):
    """Relay failover cannot be asked of this machine now, and nothing was cut. The row's later part still runs."""


class Side(NamedTuple):
    label: str       # 'EU' or 'US'
    device: object
    region: str      # the product's region id
    nodes: list      # names or addresses of the region's node


def listed(name, default=None):
    values = [part.strip() for part in config.setting(name, default=default).split(',') if part.strip()]
    if not values:
        raise V.SetupError(f'{name} is empty')
    return values


def settings():
    return {
        'EU': {'hosts': listed('E2E_G32_EU_HOSTS', 'az-sec-1,az-sec-2'), 'nodes': listed('E2E_G32_EU_NODE'),
               'region': config.setting('E2E_G32_EU_REGION', default='')},
        'US': {'hosts': listed('E2E_G32_US_HOSTS', 'az-wu2-2'), 'nodes': listed('E2E_G32_US_NODE'),
               'region': config.setting('E2E_G32_US_REGION', default='us')},
    }


def status(t, device):
    return common.pb_json(t, device, 'status', '--json', timeout=60)


def home_region(t, device):
    return (status(t, device).get('home_relay') or {}).get('region') or ''


@contextlib.contextmanager
def connected(t, side, peer):
    """`side` holds a pb exec to `peer` open inside the with, and home relays are read while it does: the claim is
    about a machine in use. (The product now names a home on an idle machine too: it probes the relays itself.)"""
    command = ('exec', peer.device.name, '--timeout', f'{HOLD}s', '--', 'sleep', str(HOLD))
    running = side.device.spawn_pb(*command)
    try:
        yield
    finally:
        running.kill()  # the ssh to the machine; the pb it started there is ended too
        pattern = '[e]xec ' + ' '.join(command[1:])  # the bracket keeps pkill from matching its own shell
        side.device.sh(f'pkill -f -- {shlex.quote(pattern)} || true', timeout=40)


def require_home(t, side, region, bound, what):
    def probe():
        got = home_region(t, side.device)
        assert got == region, (f'{side.label} machine (host {side.device.label}): home relay region is {got!r}, '
                               f'expected {region!r}')
        return got
    return t.wait_until(probe, bound, what, interval=3)


def require_moved(t, side, allowed, bound, what):
    """`side` names a home relay in one of `allowed`: after a cut the product picks the nearest region still answering,
    which with more than two hosted regions need not be the other test region."""
    def probe():
        got = home_region(t, side.device)
        assert got in allowed, (f'{side.label} machine (host {side.device.label}): home relay region is {got!r}, '
                                f'expected one of {sorted(allowed)}')
        return got
    return t.wait_until(probe, bound, what, interval=3)


def hosted_relays(t, device):
    """{region id: row} of Paperboat's own relay regions in `pb relay list`."""
    value = common.pb_json(t, device, 'relay', 'list', '--json', timeout=90)
    return {row.get('region'): row for row in value.get('relays') or [] if row.get('source') != 'self-hosted'}


def hosted_edges(t, device):
    value = common.pb_json(t, device, 'edge', 'list', '--json', timeout=90)
    return {row.get('id'): row for row in value.get('regions') or [] if row.get('source') != 'self-hosted'}


def other_region(t, device, us_region):
    others = sorted(region for region in hosted_relays(t, device) if region and region != us_region)
    if len(others) != 1:
        raise V.SetupError(f'cannot tell which relay region is the EU one: besides {us_region!r}, pb relay list has '
                           f'{others}; set E2E_G32_EU_REGION')
    return others[0]


def exec_works(t, client, target):
    marker = t.unique('exec')
    result = client.pb('exec', target.name, '--timeout', '60s', '--', 'sh', '-c', f'echo {marker}; exit 7',
                       timeout=120)
    t.equal(result.code, 7, f'pb exec exit code ({result.stderr[-600:]})')
    t.equal(result.stdout.strip(), marker, 'pb exec output')


def carried_by(t, client, target, homes):
    """What `pb status` on the client says carries a pb exec while it is open: direct (no relay carries it) or a relay
    and its region, which must be one of the two machines' homes. No command says which edge or relay node it was."""
    running = client.spawn_pb('exec', target.name, '--timeout', '90s', '--', 'sleep', '45')

    def probe():
        entry = next((item for item in status(t, client).get('machines') or []
                      if item.get('id') == target.machine_id or item.get('alias') == target.name), None)
        assert entry, f'pb status does not list {target.name}'
        live = [item for item in entry.get('transport_consumers') or [] if item.get('active_consumers')]
        if not live and entry.get('selected_path') not in (None, '', 'none'):
            # nothing publishes consumers for exec: the daemon fills selected_path from its own live connections
            live = [{'path': entry.get('selected_path'), 'relay_region': entry.get('relay_region')}]
        assert live and all(item.get('path') in PATHS for item in live), (
            f'pb status reports no path in use to {target.name}: selected_path={entry.get("selected_path")!r}, '
            f'consumers={entry.get("transport_consumers")}')
        return [(item.get('path'), item.get('relay_region') or '') for item in live]
    paths = t.wait_until(probe, 40, f'pb status to name the path of the open pb exec to {target.name}', interval=2)
    done = running.wait(90)
    t.equal(done.code, 0, f'the observed pb exec ({done.stdout[-400:]})')
    said = []
    for path, region in paths:
        if path in RELAYED:
            t.check(region in homes, f'relayed through region {region!r}, which is neither machine\'s home {homes}')
            said.append(f'relay in region {region}')
        else:
            said.append('direct, no relay')
    return ', '.join(said)


@contextlib.contextmanager
def cut_off(t, device, addresses, what, just_before=None):
    """`device` cannot reach `addresses` inside the with; yields when the rules went on. Proven both ways: they
    answered before, they do not now, and the block is still there when the body ends. just_before() runs when
    nothing but the block itself is left to do, and cuts nothing if it raises."""
    answering = [address for address in addresses if netblock.reaches(device, address)]
    if not answering:
        raise V.SetupError(f'a cut of {what} cannot be proven: none of {addresses} answers {device.label} on 443')
    if just_before:
        just_before()
    with netblock.blocked(t, device, addresses, what) as block:
        at = time.monotonic()
        still = [address for address in answering if netblock.reaches(device, address)]
        if still:
            raise V.SetupError(f'the block did not cut {device.label} off from {still}')
        yield at
        block.require_present()


def address_for_curl(address):
    return f'[{address}]' if ':' in address else address


def pinned(device, host, address, body):
    """A probe: https://host/ from `device`, sent to exactly `address`, answers 200 with the origin's body."""
    def probe():
        done = device.sh(f'curl -sS --max-time 10 -H {shlex.quote(f"{common.KEY_HEADER}: {common.key_of(host)}")} --resolve {shlex.quote(f"{host}:443:{address_for_curl(address)}")} '
                         f'-w {shlex.quote(chr(10) + "%{http_code}")} {shlex.quote(f"https://{host}/")}', timeout=40)
        answer, _, code = done.stdout.rstrip().rpartition('\n')
        assert done.code == 0 and code == '200' and answer.strip() == body, (
            f'https://{host}/ at {address}: curl exit {done.code}, HTTP {code!r}, {done.output[-300:]}')
        return True
    return probe


def probe_script(hosts, address, body):
    """Requests every publication through `address` every 2 s until `stop` appears: one `<time> <kind> <code> <body
    matched>` line each, then `end`."""
    pairs = ' '.join(shlex.quote(f'{kind} {host} {common.key_of(host)}') for kind, host in hosts.items())
    return '\n'.join([
        'cd "$(dirname "$0")" || exit 1',
        f'limit=$(( $(date +%s) + {PROBE_LIMIT} ))',
        'while [ ! -e stop ] && [ "$(date +%s)" -lt "$limit" ]; do',
        f'  for pair in {pairs}; do',
        '    set -- $pair',
        '    rm -f "body-$1"',
        f'    code=$(curl -sS -o "body-$1" -w "%{{http_code}}" --max-time 10 -H "{common.KEY_HEADER}: $3" --resolve "$2:443:'
        f'{address_for_curl(address)}" "https://$2/" 2>>errors) || code="$code-curl-failed"',
        f'    match=0; [ "$(cat "body-$1" 2>/dev/null)" = {shlex.quote(body)} ] && match=1',
        '    echo "$(date +%s) $1 $code $match" >> log',
        '  done',
        '  sleep 2',
        'done',
        'echo end >> log', ''])


class Visitor:
    """The request loop on the visiting machine, pinned to one edge address."""

    def __init__(self, t, device, hosts, address, body):
        self.device = device
        self.directory = device.sh('mktemp -d ' + shlex.quote(device.workdir + '/visit.XXXXXX')).ok().stdout.strip()
        device.write(self.directory + '/probe.sh', probe_script(hosts, address, body).encode())
        t.cleanup(lambda: device.sh(f'touch {shlex.quote(self.directory)}/stop'), 'stop the visitor\'s request loop')
        device.sh(f'cd {shlex.quote(self.directory)} && (nohup sh probe.sh >/dev/null 2>&1 </dev/null &)').ok()

    def now(self):
        return int(self.device.sh('date +%s').ok().stdout.strip())

    def stop(self):
        """[(time, kind, code, matched)] of every request the loop made."""
        quoted = shlex.quote(self.directory)
        done = self.device.sh(f'cd {quoted} && touch stop && for i in $(seq 60); do grep -qx end log && break; '
                              'sleep 1; done; cat log', timeout=100)
        return samples(done.stdout)


def samples(text):
    lines = text.split('\n')
    while lines and not lines[-1]:
        lines.pop()
    if not lines or lines[-1] != 'end':
        raise V.SetupError(f'the visitor\'s request loop did not finish: {text[-400:]!r}')
    found = []
    for line in lines[:-1]:
        fields = line.split()
        if len(fields) != 4 or not fields[0].isdigit():
            raise V.SetupError(f'the visitor\'s request log has a line that cannot be read: {line[:200]!r}')
        found.append((int(fields[0]), fields[1], fields[2], fields[3] == '1'))
    return found


def judge(t, found, since, hosts):
    """Not one failed request in the whole loop, and enough of them under the cut to mean something."""
    failed = [f'{kind} at +{at - since}s: {code}{"" if matched else " wrong body"}'
              for at, kind, code, matched in found if code != '200' or not matched]
    t.check(not failed, f'{len(failed)} of {len(found)} requests through the other edge failed: {failed[:8]}')
    for kind in hosts:
        count = sum(1 for at, got, _, _ in found if got == kind and at >= since)
        if count < MIN_SAMPLES:
            raise V.SetupError(f'only {count} {kind} requests ran under the cut: too few to say none failed')


@golden('G-32', title='EU and US: exec, ssh, send across regions; regions shown; relay and edge failover, one node cut off',
        server_logs_always=True,
        platforms=(P.LINUX,),
        asserts=["each machine's home relay (pb status) is in the region of the place it runs in",
                 'exec, ssh and send work EU to US and US to EU; pb status names what carries the open exec: direct, or '
                 'a relay in one of the two home regions',
                 'pb status, pb doctor, pb relay list, pb edge list, the console Network page and the machine page '
                 'show both regions',
                 'with the relay pb status names as its home cut off, whichever of the two regions that is, the EU '
                 "machine moves its home to another region's relay within 90 s and exec still works both ways",
                 'with one edge cut off from the machines and the visitor, the tunnel and the temporary tunnel serve through the '
                 'other edge without one failed request, and the cut-off edge serves both again within 90 s of being '
                 'reachable'],
        timeout=2700, needs=['account', 'browser', 'placed:2'],
        breaks={'us-daemon-stopped': 'the US machine is taken offline before the cross-region exec, ssh and send',
                'console-relays-down': "the console's relay list API answers 503",
                'both-relays-blocked': "the other region's relay is cut off too, so the home has nowhere to move",
                'survivor-edge-blocked': 'the surviving edge is cut off from the visitor too'},
        proof_pending='not run live yet: waits for the launch coordinator\'s go')
def run(t):
    with t.setup('which hosts, regions and nodes this run uses'):
        plan = settings()
    # the placed hosts first and always EU then US (devices.acquire); the browser host is reserved afterwards
    eu_device = t.device('eu', among=plan['EU']['hosts'])
    us_device = t.device('us', among=plan['US']['hosts'])
    account = t.account()
    for label, device in (('EU', eu_device), ('US', us_device)):
        with t.setup(f'install, pair and sign in the {label} machine'):
            devices.provision(t, device, account, t.unique(label.lower()))
            common.sign_in(t, device, account)
    sshsetup.ensure_client_tools(t, eu_device)
    sshsetup.ensure_client_tools(t, us_device)
    with t.setup("the EU region's id"):
        eu_region = plan['EU']['region'] or other_region(t, eu_device, plan['US']['region'])
    eu = Side('EU', eu_device, eu_region, plan['EU']['nodes'])
    us = Side('US', us_device, plan['US']['region'], plan['US']['nodes'])
    sides = (eu, us)
    homes = (eu.region, us.region)

    cross_region(t, sides, homes)
    regions_shown(t, account, sides, homes)

    with t.setup('which node may be cut off from the test machines'):
        lost, survivor, addresses, keep = choose(t, sides)
    unmet = None
    try:
        relay_failover(t, eu, us, addresses, keep)
    except Precondition as problem:
        unmet = problem  # nothing was cut: edge failover does not depend on it
    edge_failover(t, eu, us, lost, survivor, addresses, keep)
    if unmet:
        raise unmet


def cross_region(t, sides, homes):
    eu, us = sides
    with t.step("each machine's home relay is in its own region", independent=True):
        for side, peer in ((eu, us), (us, eu)):
            with connected(t, side, peer):
                require_home(t, side, side.region, HOME_BOUND,
                             f'the {side.label} machine to name its home relay region')

    if t.broken('us-daemon-stopped'):
        us.device.go_offline()
    for client, target in ((eu, us), (us, eu)):
        way = f'{client.label} -> {target.label}'
        with t.step(f'exec, ssh and send {way}', independent=True):
            exec_works(t, client.device, target.device)
            first_connect(t, client.device, target.device)
            marker = t.unique('ssh')
            done = remote_ssh(client.device, target.device, f'echo {marker}', timeout=150)
            t.equal(done.code, 0, f'pb ssh {way} ({done.stderr[-600:]})')
            t.equal(done.stdout.strip(), marker, f'pb ssh {way} output')
            name = t.unique('send') + '.bin'
            path, digest = make(client.device, client.device.workdir, name, 1 << 20)
            common.pb_json(t, client.device, 'send', path, '--to', target.device.name, '--json', timeout=240)
            arrived(t, target.device, inbox_path(t, target.device), name, digest)
            t.note(f'carried {way}', carried_by(t, client.device, target.device, homes))
    us.device.come_online()


def regions_shown(t, account, sides, homes):
    with t.step('pb status, doctor, relay list and edge list show both regions', independent=True):
        for side, peer in (sides, sides[::-1]):
            with connected(t, side, peer):
                require_home(t, side, side.region, HOME_BOUND,
                             f'pb status on the {side.label} machine to show its region')

                def doctor():
                    done = side.device.pb('doctor', '--json', timeout=240)  # its exit code is about health, not this
                    report = common.payload(common.document(done.stdout))
                    got = (report.get('home_relay') or {}).get('region') or ''
                    assert got == side.region, f'pb doctor on the {side.label} machine: home relay region {got!r}'
                    return True
                t.wait_until(doctor, 300, f'pb doctor on the {side.label} machine to show {side.region}', interval=10)
            for command, rows, ready in (('relay', hosted_relays(t, side.device), 'reported_ready'),
                                         ('edge', hosted_edges(t, side.device), 'ready')):
                text = side.device.pb(command, 'list', timeout=90).ok().stdout
                for region in homes:
                    t.check(region in rows, f'pb {command} list on the {side.label} machine has no {region!r}: '
                                            f'{sorted(str(key) for key in rows)}')
                    t.equal(rows[region].get('status'), ready, f'pb {command} list: status of {region}')
                    t.check(region in text, f'the pb {command} list table does not show {region!r}: {text[-600:]}')

    eu = sides[0]
    session = t.browser(account, name='regions')
    with t.step('the console shows both regions on Network and on the machine page', independent=True):
        relays, edges = hosted_relays(t, eu.device), hosted_edges(t, eu.device)
        for region in homes:
            t.check(region in relays and region in edges, f'region {region!r} is missing from pb relay or edge list')
        shown = session.run('g32_regions', args={'relays': [relays[region]['name'] for region in homes],
                                                 'edges': [edges[region]['name'] for region in homes],
                                                 'machineId': eu.device.machine_id,
                                                 'relaysDown': t.broken('console-relays-down')}, timeout=780)
        t.note('console_regions', shown)


def choose(t, sides):
    """(the side to cut off, the other, {label: its node's addresses}, what must stay reachable). A node whose address a test machine or the controller
    also needs for something else is never blocked: the other one is cut instead and the gap is noted."""
    eu, us = sides
    keep = netblock.needed([eu.device, us.device], netblock.protected_names())
    addresses = {side.label: list(dict.fromkeys(netblock.resolve(eu.device, side.nodes)
                                                + netblock.resolve(us.device, side.nodes))) for side in sides}
    shared = sorted(set(addresses['EU']) & set(addresses['US']))
    if shared:
        raise V.SetupError(f'E2E_G32_EU_NODE and E2E_G32_US_NODE resolve to the same address: {shared}')
    reasons = {side.label: netblock.clashes(addresses[side.label], keep) for side in sides}
    free = [side for side in sides if not reasons[side.label]]
    if not free:
        raise V.SetupError(f'neither node can be cut off safely: {reasons}')
    lost = free[0]
    survivor = us if lost is eu else eu
    for side in sides:
        if reasons[side.label]:
            t.note(f'NOT COVERED: losing the {side.label} node', f'it cannot be blocked: {"; ".join(reasons[side.label])}')
    t.note('edge cut in this run', f'the {lost.label} node {addresses[lost.label]}')
    return lost, survivor, addresses, keep


def also_cut(t, device, addresses, keep, what):
    """A sabotage's second block, under the same rule as the first."""
    refused = netblock.clashes(addresses, keep)
    if refused:
        raise V.SetupError(f'this sabotage needs both nodes blockable: {refused}')
    return cut_off(t, device, addresses, what)


def settled_home(t, side):
    """The region pb status names as `side`'s home relay once it has held for SETTLE seconds."""
    def probe():
        first = home_region(t, side.device)
        assert first, 'pb status names no home relay'
        t.pause(SETTLE, 'a home relay just chosen can still change')
        again = home_region(t, side.device)
        assert again == first, f'the home relay moved from {first!r} to {again!r}'
        return first
    return t.wait_until(probe, HOME_BOUND, f'a settled home relay on the {side.label} machine', interval=3)


def relay_to_cut(t, subject, peer, addresses, keep):
    """(the home region, the side whose node serves it, the side to move to): the relay pb status names as the
    subject's home, in whichever of the two regions it is. Raises Precondition, with nothing cut, when no home is
    named, it is neither of the two, cutting it would take something the harness or the subject needs, or there is
    no other relay to move to."""
    who = f'the {subject.label} machine'
    try:
        home = settled_home(t, subject)
    except V.CheckFailed as problem:
        raise Precondition(f'relay failover, nothing cut: {who} named no home relay while it held its own pb exec '
                           f'({problem})') from None
    by_region = {side.region: side for side in (subject, peer)}
    if home not in by_region:
        raise Precondition(f'relay failover, nothing cut: {who} has its home in region {home!r}, which is neither of '
                           f'the two whose nodes this run knows ({sorted(by_region)})')
    cut = by_region[home]
    other = peer if cut is subject else subject
    what = f'the {cut.label} relay (region {home}), the home of {who}'
    refused = netblock.clashes(addresses[cut.label], keep)
    if refused:
        raise Precondition(f'relay failover, nothing cut: cutting {what}, would take what the harness or the machine '
                           f'needs for something else: {"; ".join(refused)}')
    both = sorted(set(addresses[cut.label]) & set(addresses[other.label]))
    if both:
        raise Precondition(f'relay failover, nothing cut: cutting {what}, would cut the {other.label} relay too: {both}')
    if not any(netblock.reaches(subject.device, address) for address in addresses[other.label]):
        raise Precondition(f'relay failover, nothing cut: {who} cannot reach the {other.label} relay '
                           f'{addresses[other.label]}, so there is no relay to move to from {what}')
    return home, cut, other


def relay_failover(t, eu, us, addresses, keep):
    subject, peer = eu, us
    moved = False
    with connected(t, subject, peer):  # the home relay exists, and can be seen to move, only while this is open
        try:
            home, cut, other = relay_to_cut(t, subject, peer, addresses, keep)

            def still_home():
                now = home_region(t, subject.device)
                if now != home:
                    problem = (f'relay failover, nothing cut: the home relay moved from {home!r} to {now!r} by itself '
                               'just before the cut')
                    t.note('relay_failover', problem)
                    raise Precondition(problem)
        except Precondition as problem:
            t.note('relay_failover', str(problem))
            raise
        where = 'its own region' if home == subject.region else f'NOT its own region {subject.region}'
        # read before the cut; the sabotage cuts the other test region's relay only, so it still asks for that one
        allowed = {other.region}
        if not t.broken('both-relays-blocked'):
            allowed |= {region for region in hosted_relays(t, subject.device) if region and region != home}
        with t.step(f'relay failover: the {subject.label} machine, home in region {home} ({where}), loses the '
                    f'{cut.label} relay and moves to another region\'s relay within {MOVE_BOUND} s', independent=True):
            with cut_off(t, subject.device, addresses[cut.label], f'the {cut.label} home relay',
                         just_before=still_home) as at:
                t.note('relay_cut', f'cut the {cut.label} relay {addresses[cut.label]} on the {subject.label} machine '
                                    f'only; its home was region {home}, {where}')
                if not any(netblock.reaches(subject.device, address) for address in addresses[other.label]):
                    raise V.SetupError(f'the cut of the {cut.label} relay also lost the {other.label} relay')
                second = contextlib.nullcontext()
                if t.broken('both-relays-blocked'):
                    second = also_cut(t, subject.device, addresses[other.label], keep,
                                      f'the {other.label} relay (sabotage)')
                with second:
                    now = require_moved(t, subject, allowed, max(1, MOVE_BOUND - (time.monotonic() - at)),
                                        f'the home relay to leave {home!r} within {MOVE_BOUND} s of the cut')
                    t.note('relay_failover_seconds', round(time.monotonic() - at, 1))
                    t.note('relay_failover_to', now)
                    exec_works(t, subject.device, peer.device)
                    exec_works(t, peer.device, subject.device)
                    moved = True
    if not moved:
        return
    # no promise to hold the product to: it picks by measured delay, so the old relay can win again. Recorded only.
    started = time.monotonic()
    try:
        with connected(t, subject, peer):
            require_home(t, subject, home, RETURN_WATCH, 'the home relay to return after the unblock')
        t.note('after the unblock', f'home returned to {home} after {time.monotonic() - started:.0f}s')
    except V.CheckFailed as problem:
        t.note('after the unblock', f'home had not returned within {RETURN_WATCH}s (not asserted): {problem}'[:600])


def publish(t, origin, port):
    """{kind: public host} of a tunnel and a temporary tunnel of the origin's port."""
    created = common.pb_json(t, origin, 'tunnel', 'create', t.unique('tun'), '--port', str(port), '--ttl', '30m',
                             '--wait', '--timeout', '90s', '--json', timeout=150)
    identity = created['tunnel']['id']
    t.cleanup(lambda: confirmed(t, origin, 'tunnel', 'delete', identity), f'tunnel {identity}')
    temporary = common.pb_json(t, origin, 'preview', f'http://127.0.0.1:{port}', '--background', '--ttl', '30m',
                             '--json', timeout=240)
    t.cleanup(lambda: origin.pb('tunnel', 'delete', temporary['id'], timeout=90).ok(), f'temporary tunnel {temporary["id"]}')
    urls = {'tunnel': (identity, created['tunnel']['stable_endpoint']), 'temporary tunnel': (temporary['id'], temporary['stable_endpoint'])}
    for kind, (item, url) in urls.items():
        common.access_key(t, origin, item, url)
    return {kind: url.split('://', 1)[1].split('/')[0] for kind, (_, url) in urls.items()}


def edge_addresses(t, visitor, hosts, lost, survivor, addresses):
    """(address of the lost edge, address of the other) as each publication's public name gives them to the visitor,
    which must hold both regions' nodes: that is what puts a visitor on the other edge."""
    def probe():
        found = {kind: netblock.resolve(visitor, [host]) for kind, host in hosts.items()}
        picked = []
        for side in (lost, survivor):
            common_to_all = [address for address in addresses[side.label]
                             if all(address in published for published in found.values())]
            assert common_to_all, (f"the public names do not publish the {side.label} edge {addresses[side.label]}: "
                                   f'{found}')
            picked.append(sorted(common_to_all, key=netblock.family)[0])
        return tuple(picked)
    return t.wait_until(probe, SERVE_BOUND, 'the public names to publish both edges', interval=5)


def edge_failover(t, origin_side, visitor_side, lost, survivor, addresses, keep):
    origin, visitor = origin_side.device, visitor_side.device
    body = f'PB_G32_{t.unique("body")}'
    with t.setup('a local web server on the EU machine'):
        port = origin.serve_http(body)
    hosts, lost_address, unblocked = {}, None, None  # unblocked: set only once both machines were really cut

    with t.step(f'edge failover: tunnel and temporary tunnel serve through the {survivor.label} edge while the {lost.label} '
                'edge is cut off, without a failed request', independent=True):
        hosts.update(publish(t, origin, port))
        lost_address, survivor_address = edge_addresses(t, visitor, hosts, lost, survivor, addresses)
        for kind, host in hosts.items():
            for address in (lost_address, survivor_address):
                t.wait_until(pinned(visitor, host, address, body), SERVE_BOUND,
                             f'the {kind} to be served at {address} before the cut', interval=3)
        loop = Visitor(t, visitor, hosts, survivor_address, body)
        what, cut = f'the {lost.label} edge', False
        try:
            with cut_off(t, visitor, addresses[lost.label], what), cut_off(t, origin, addresses[lost.label], what):
                cut = True
                second = contextlib.nullcontext()
                if t.broken('survivor-edge-blocked'):
                    second = also_cut(t, visitor, addresses[survivor.label], keep,
                                      f'the {survivor.label} edge (sabotage)')
                with second:
                    since = loop.now()
                    t.pause(OBSERVE, 'tunnel and temporary tunnel must keep serving for this long with one edge cut off')
                    judge(t, loop.stop(), since, hosts)
        finally:
            if cut:
                unblocked = time.monotonic()

    with t.step(f'the cut-off {lost.label} edge serves both again within {BACK_BOUND} s of being reachable',
                independent=True):
        t.check(lost_address and unblocked, 'the edge was never cut off: nothing to recover from')
        for kind, host in hosts.items():
            t.wait_until(pinned(visitor, host, lost_address, body),
                         max(1, BACK_BOUND - (time.monotonic() - unblocked)),
                         f'the {kind} to be served at {lost_address} again within {BACK_BOUND} s', interval=3)
        t.note('edge_back_seconds', round(time.monotonic() - unblocked, 1))
