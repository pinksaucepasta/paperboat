"""Which golden rows can share a cell's fixture (grouped mode), in which named group, and the plan of cells that follows.

THE table below is the only place a row is classified: row writers never touch it, the E2E lead adds new rows here at
integration (`selftests/test_plan.py` fails for any id in meta.IDS that is missing and prints the line to add).

    SHARED  does not harm the cell's account, its paired machines, its team or its browser runner: runs in its group's
            cell, on whatever the rows before it left. It never claims a fresh machine of its own (t.device).
    LAST    destructive to the shared fixture (stops or rotates a machine, signs the account out, changes its plan,
            uninstalls, buys a team of its own). Runs in its group's cell after every SHARED row of the group, in
            `order` (smaller first: the rows the runner can repair come before the ones that end the fixture).
    OWN     needs hosts nobody else may use: a fresh machine (installer, pairing, login, revoke), a stock image, a
            network cut, hosts placed by region, a pristine account. Runs in a cell of its own, as it does today.

A SHARED or LAST row names its **group**. A group is one cell per platform and copy, with one sign-up, the union of its
rows' machines and one browser runner; several groups run in parallel, so no cell is the whole golden. Groups are chosen
by what rows need alike (a pair of machines, a browser, a team) and balanced by minutes (`python3 -m e2e plan` prints
them). A row whose platform is not the group's platform is simply not in that platform's cell (G-19 is WEB only, G-18
is not), so rows of one group may differ per platform.

A group cell (core/group.py) signs one throwaway account up, claims the union of its rows' hosts once, shares one browser
runner per account, pairs a machine to an account when the first row asks for one, and buys a team when the first row
needs it.
"""
import dataclasses
import json
import os
from pathlib import Path
import statistics

from e2e.core import meta, platforms as P

SHARED, LAST, OWN = 'SHARED', 'LAST', 'OWN'
KINDS = (SHARED, LAST, OWN)


@dataclasses.dataclass(frozen=True)
class Row:
    kind: str
    why: str          # one line: what the row does that decides it
    order: int = 0    # LAST rows: the one that ends the fixture has the biggest number
    group: str = ''   # SHARED and LAST rows: the cell they share (names below); OWN rows have none
    box: str = ''     # why the row's checks are the same on a fresh Docker container as on a Linux host ('' = not eligible)


def shared(group, why, box=''):
    return Row(SHARED, why, 0, group, box)


def last(group, order, why, box=''):
    return Row(LAST, why, order, group, box)


def own(why, box=''):
    return Row(OWN, why, 0, '', box)


ROWS = {
    'G-01': shared('web-pages', 'signs a second account up in a visitor browser of its own and deletes it after; no machine'),
    'G-02': last('web-account', 95, 'signs out: the server session the cell account\'s API copy shares ends, later API calls are 401'),
    'G-03': own('pb login on a fresh unpaired machine with two accounts, wrong-account approval', box="pb login --no-browser and the approval in a stock container, as G-07's user-foreground container does"),
    'G-04': own('Linux installer + pb setup on a fresh machine; uninstalled at its cleanup'),
    'G-05': own('macOS installer + pb setup + keychain on a fresh Mac; uninstalled at its cleanup'),
    'G-06': own('Windows installer + pb setup on a fresh host; uninstalled at its cleanup'),
    'G-07': own('stock containers without systemd: restarts the container, kill -9 of the daemon, foreign-owned inbox', box='it is the container row already; its containers can share hosts (density) instead of one host each'),
    'G-08': own('pairs fresh machines with one-shot tokens and asserts the account lists exactly one machine', box='pb pair with a token in a container: the row has a container branch (hostname, foreground daemon)'),
    'G-09': last('presence', 10, 'stops the observed machine (pb service stop, Windows OS stop); it is started again at the row\'s end'),
    'G-10': shared('presence', 'console terminal on a paired machine; sessions it opens are its own', box="terminal sessions over the daemon's websocket; no service manager involved"),
    'G-11': shared('presence', 'pb new/detach/attach on a paired machine; the session it leaves is its own', box='pb new/detach/attach is the daemon and a pty'),
    'G-12': shared('pair', 'takes the target offline for the offline-error step; brings it back at the row\'s end', box="exec output, exit code, stdin; the offline error is the server's presence, a stopped foreground daemon is as offline"),
    'G-13': last('pair', 30, 'rotates the target\'s sshd host keys and restarts its daemon; later rows must trust it anew'),
    'G-14': shared('publish', 'scp/sftp/rsync between two paired machines; removes the files it made', box='scp/sftp/rsync over the managed ssh path; sshsetup.py already sets sshd up in a stock container'),
    'G-15': shared('team', 'send/approve over the shared team and machines; shares and inbox policy only on its receiver', box='send/approve/decline between machines, as G-07 already proves in containers'),
    'G-16': shared('publish', 'pb preview on a paired machine; Ctrl+C stops it, list agrees', box='a preview is a local port and the edge'),
    'G-17': shared('publish', 'tunnel create and delete on a paired machine', box='a tunnel is a local port and the edge'),
    'G-18': shared('publish', 'preview and tunnel torn down in the row; a signed-out visitor and the owner in browsers', box='preview and tunnel as above; the visitors are browsers on the browser runner'),
    'G-19': shared('web-pages', 'reads console pages of the cell account; a machine is removed only under its sabotage switch', box='reads console pages; the machine only has to be Online'),
    'G-20': shared('web-account', 'reads /billing and /usage of a Free account; runs before G-24 changes the plan'),
    'G-21': own('signs a fresh machine in with an api token and revokes the token', box='api-token sign-in, revoke and logout on a second machine; no service manager involved'),
    'G-22': shared('publish', 'config sync init/apply on a paired machine against a repo of its own'),
    'G-23': last('team', 40, 'buys a team of its own (pb team create, Stripe), invites a new member, shares the machine with the team', box='team commands and a terminal on the shared machine; no service manager involved'),
    'G-24': last('web-account', 50, 'Free to Pro: the account stays on Pro, every Free-plan assertion after it would break'),
    'G-25': own('installs the previous published release on a fresh machine, updates it, rolls back broken ones'),
    'G-26': last('uninstall', 90, 'pb uninstall of the paired machine, then reinstall and re-pair it under a new record'),
    'G-27': own('fresh machine: install, stop the daemon, repair, bugreport upload'),
    'G-28': shared('web-pages', 'marketing pages in a signed-out browser; no account, no machine'),
    'G-29': shared('web-account', 'reads /network of the cell account; adds nothing'),
    'G-30': own('asserts the account\'s activity feed from empty in order, which no other row may have touched', box='the machine only has to be added and Online for the activity feed'),
    'G-31': shared('web-pages', 'records and replays a session on a paired machine; the vault it makes stays on the account', box="a recording is the daemon's pty and the console player"),
    'G-32': own('network cuts, relay and edge failover on hosts placed in EU and US'),
    'G-33': own('the published one-liner on a Mac/Windows host no pb was ever installed on; uninstalled at its end'),
    'G-34': own('recipe machines pulling a private GitHub config; two fresh machines, revoked at its end, no cell account'),
    'G-35': own('recipe env vault on a fresh target machine that ends uninstalled'),
}


def groups():
    """{group name: [ids]} of the SHARED and LAST rows."""
    named = {}
    for test_id, row in ROWS.items():
        if row.group:
            named.setdefault(row.group, []).append(test_id)
    return named


def todo_line(test_id):
    """The line to add to ROWS for a row nobody classified yet."""
    return (f"    '{test_id}': shared('<group>', '<what it does that lets it share>'),  "
            f"# or last('<group>', <order>, '<what it breaks>') or own('<why it needs hosts of its own>')")


def unclassified_message(ids):
    names = ', '.join(sorted(groups())) or 'none yet'
    lines = '\n'.join(todo_line(test_id) for test_id in ids)
    return (f'{len(ids)} row(s) in meta.IDS are not classified in e2e/core/plan.py ROWS. Add, inside ROWS, one line each '
            f'(SHARED: does not harm the cell\'s account, machines, team or browser; LAST: destructive to them, runs '
            f'after the SHARED rows of its group, smaller order first; OWN: needs a fresh machine or hosts of its own). '
            f'Groups: {names} (a new name makes a new cell):\n{lines}')


def classified(test_id):
    """The Row of an id; KeyError, with the line to add, for an id nobody classified."""
    try:
        return ROWS[test_id]
    except KeyError:
        raise KeyError(unclassified_message([test_id])) from None


def unclassified():
    return [test_id for test_id in meta.IDS if test_id not in ROWS]


def kind(test_id):
    return classified(test_id).kind


def order_rows(ids):
    """The ids of one group cell in the order they run: SHARED rows (in id order), then LAST rows by `order`. OWN rows
    are refused: they never belong to a group cell."""
    ids = list(ids)
    for test_id in ids:
        if kind(test_id) == OWN:
            raise ValueError(f'{test_id} is OWN: it runs in a cell of its own')
    firsts = sorted(i for i in ids if kind(i) == SHARED)
    lasts = sorted((i for i in ids if kind(i) == LAST), key=lambda i: (ROWS[i].order, i))
    return firsts + lasts


def check_order(ids):
    """ids as a group cell was asked to run them: a SHARED row after a LAST one is a bug of whoever planned it."""
    seen_last = None
    for test_id in ids:
        if kind(test_id) == LAST:
            seen_last = seen_last or test_id
        elif seen_last:
            raise ValueError(f'{test_id} is {kind(test_id)} but follows {seen_last}, which is LAST: LAST rows end the cell')
    return list(ids)



# A Linux host with 4 vCPU and about 8 GB (a pool runner; fixtures/hostbudget.py counts 4 browser slots on 7.5 GB or more)
# holds 4 device containers: a pb daemon with a shell is about 150 MB and a few percent of one CPU, a stock image 100 MB on
# disk; the headroom is for the build copy, docker itself and a row's transfers. E2E_BOX_DENSITY or `plan --box-density`.
BOX_DENSITY = int(os.environ.get('E2E_BOX_DENSITY') or 4)

GROUPED = P.HOSTS + (P.WEB,)  # the platforms a group cell exists for; a container row is always a cell of its own


@dataclasses.dataclass(frozen=True)
class Group:
    """One grouped cell: the rows (Test objects, in the order they run) of one named group, platform and copy."""
    name: str
    platform: str
    copy: int
    tests: tuple
    box: bool = False  # its machines are Docker containers on one claimed Linux host (`plan --containers`)

    @property
    def ids(self):
        return [test.id for test in self.tests]


def group_cells(tests, ids=None, platforms=None, copies=3, containers=False):
    """([Group], [(Test, platform, copy)]): the group cells (one per group name, platform and copy) and the cells of
    their own (OWN rows, container rows) of the selection. The same selection rules as runner.plan: an unknown id or an
    empty selection is an error. `containers`: on Linux (and the web cells, whose machines are Linux), the rows whose
    Row.box says their checks are the same in a container run in a `<name>-box` cell of Docker containers on one host."""
    unknown = sorted(set(ids or ()) - set(tests))
    if unknown:
        raise ValueError(f'no such test: {", ".join(unknown)}')
    chosen = [tests[test_id] for test_id in sorted(ids or tests)]
    cells, own = [], []
    for platform in sorted({platform for test in chosen for platform in test.platforms}):
        if platforms and platform not in platforms:
            continue
        here = [test for test in chosen if platform in test.platforms]
        named = {}
        for test in here:
            if platform in GROUPED and kind(test.id) != OWN:
                named.setdefault(ROWS[test.id].group, []).append(test)
        by_id = {test.id: test for test in here}
        boxed = {}
        if containers and platform in (P.LINUX, P.WEB):
            for name in list(named):
                boxed[name] = [t for t in named[name] if ROWS[t.id].box]
                named[name] = [t for t in named[name] if not ROWS[t.id].box]
        for copy in range(1, copies + 1):
            for name in sorted(named):
                if named[name]:
                    cells.append(Group(name, platform, copy, tuple(by_id[i] for i in order_rows(t.id for t in named[name]))))
            for name in sorted(boxed):
                if boxed[name]:
                    cells.append(Group(f'{name}-box', platform, copy,
                                       tuple(by_id[i] for i in order_rows(t.id for t in boxed[name])), True))
            grouped = {test.id for rows in list(named.values()) + list(boxed.values()) for test in rows}
            own += [(test, platform, copy) for test in here if test.id not in grouped]
    if not cells and not own:
        raise ValueError('the selection has no cells')
    return cells, own


# ---- what a plan costs ---------------------------------------------------------------------------------------------
# The coordinator's audit of the old golden: 2,443 of its 4,327 cell-minutes were setup (host queues, sign-up and sign-in
# slot waits, installs, pairing). A row's measured seconds are split by that share; a group cell pays the setup of its
# hungriest row once and the rest of every row's seconds.
SETUP_SHARE = 0.56
MIN_BODY = 30  # seconds a row takes at least once the setup is paid
GOLDEN_RUNS = ('mac', 'windows', 'linux', 'containers', 'held25', 'rr-web', 'rr-mac')  # run dirs of the last golden
JOBS = (8, 12)


def last_golden_roots():
    root = Path(os.environ.get('E2E_RUNS', Path.home() / 'e2e-runs')) / 'confirm'
    return [root / name for name in GOLDEN_RUNS]


def measured(roots=None):
    """{(id, platform): (seconds, where from)} from the results.json of the last golden's run dirs: the median of the
    PASS cells, else of the FAIL ones (a SETUP-FAIL says nothing about the row)."""
    found = {}
    for root in roots if roots is not None else last_golden_roots():
        try:
            records = json.loads((Path(root) / 'results.json').read_text())
        except (OSError, ValueError):
            continue
        for record in records:
            if record.get('seconds') and record.get('verdict') in ('PASS', 'FAIL'):
                found.setdefault((record['id'], record['platform'], record['verdict']), []).append(record['seconds'])
    table = {}
    for (test_id, platform, verdict), seconds in found.items():
        if verdict == 'PASS' or (test_id, platform) not in table:
            table[(test_id, platform)] = (statistics.median(seconds), f'last golden, {verdict} x{len(seconds)}')
    return table


def seconds_of(test, platform, table, data=None):
    """(seconds one cell of this row took, where the number comes from): the last golden's, else durations.json's p95,
    else half the row's timeout (never run)."""
    if (test.id, platform) in table:
        return table[(test.id, platform)]
    from e2e.fixtures import durations
    p95 = durations.measured_p95(data, test.id, platform) if data else None
    return (float(p95), 'durations.json p95') if p95 else (test.timeout / 2, 'half the timeout (never run)')


def box_hosts(devices):
    """Linux hosts for `devices` containers: BOX_DENSITY to a host, and two hosts at least once there are two devices, so
    that a pair of them still crosses a real network and the relay path (a same-host pair may take a local path)."""
    return 0 if not devices else max(2 if devices >= 2 else 1, -(-devices // BOX_DENSITY))


def hosts_of(test, platform, box=False):
    """{pool: hosts} a cell of the row holds all the time: Linux (devices, the browser runner), and the Mac or Windows
    host when the row claims one (the platform's machine is one of the devices). `box`: its devices are containers."""
    from e2e.fixtures import hostbudget
    browser = int(hostbudget.wants_browser(test))
    devices = hostbudget.linux_need(test, platform) - browser
    # the browser runner is shared by up to browser_slots() cells (fixtures/hostbudget.py): a share of a host
    pools = {'linux': (box_hosts(devices) if box else devices) + browser / hostbudget.browser_slots()}
    if platform in (P.MACOS, P.WINDOWS) and any(need.startswith('devices:') for need in test.needs):
        pools[platform] = 1
    return {name: count for name, count in pools.items() if count}


def accounts_of(test):
    """Sign-ups a cell of the row makes, from its needs (`account`, `account:2`, `accounts:2`; a team adds the member)."""
    counts = [int(n.partition(':')[2] or 1) for n in test.needs if n.startswith('account')]
    most = max(counts, default=0)
    return max(most, 2) if 'team' in test.needs else most


def installs_of(test):
    return sum(int(n.partition(':')[2]) for n in test.needs if n.startswith('devices:'))


def boxed(test, platform, containers):
    """A cell of its own is run in containers: asked for, the row says its checks are the same, and its machines are
    Linux ones (a Mac or Windows row tests that OS)."""
    return bool(containers and platform not in (P.MACOS, P.WINDOWS) and ROWS.get(test.id, Row('', '')).box)


def own_cost(test, platform, table, data, containers=False):
    seconds, source = seconds_of(test, platform, table, data)
    return {'seconds': seconds, 'hosts': hosts_of(test, platform, boxed(test, platform, containers)), 'source': source, 'accounts': accounts_of(test),
            'installs': installs_of(test), 'jobs': job_pool(platform), 'label': f'{test.id} {platform}',
            'setup': seconds * SETUP_SHARE,
            'why': ROWS[test.id].why if test.id in ROWS else ''}


def group_cost(group, table, data):
    """What one group cell costs: the setup of its hungriest row once, then every row without its setup."""
    from e2e.core import group as G
    wanted = G.setups(group.tests, group.platform)
    machines = sum(wanted['devices'].values())
    rows = [seconds_of(test, group.platform, table, data) for test in group.tests]
    fixture = max(seconds for seconds, _ in rows) * SETUP_SHARE
    body = sum(max(seconds * (1 - SETUP_SHARE), MIN_BODY) for seconds, _ in rows)
    from e2e.fixtures import hostbudget
    linux = (box_hosts(machines) if group.box else machines - (1 if group.platform in (P.MACOS, P.WINDOWS) and machines else 0)) \
        + int(wanted['account']) / hostbudget.browser_slots()
    hosts = {'linux': linux}
    if group.platform in (P.MACOS, P.WINDOWS) and machines:
        hosts[group.platform] = 1
    return {'seconds': fixture + body, 'fixture': fixture, 'body': body, 'hosts': {k: v for k, v in hosts.items() if v},
            'source': ', '.join(sorted({source for _, source in rows})), 'jobs': job_pool(group.platform),
            'accounts': max((accounts_of(t) for t in group.tests), default=0), 'installs': machines, 'setup': fixture,
            'label': f'{group.name} {group.platform}', 'why': ''}


POOL_SCRIPTS = {'linux': ('linuxpool.sh', r'^MAX=(\d+)'), 'macos': ('macpool.sh', r'^MAX=(\d+)'),
                'windows': ('winpool.sh', r'^SLOTS=\(([\d ]+)\)')}
POOL_DEFAULT = {'linux': 60, 'macos': 15, 'windows': 14}  # what the scripts said on 2026-12-02, if they cannot be read


def pool_sizes():
    """{pool: machines} from the pool scripts' own limits (tools/device-smoke/*pool.sh: MAX, or the slot list): what the
    pool can hold, not what is up now. Nothing about which hosts exist is read or printed."""
    import re
    from e2e.core import config
    sizes = dict(POOL_DEFAULT)
    for pool, (name, pattern) in POOL_SCRIPTS.items():
        try:
            found = re.search(pattern, (config.DEVICE_SMOKE / name).read_text(), re.MULTILINE)
        except OSError:
            continue
        if found:
            sizes[pool] = len(found[1].split()) if ' ' in found[1] or pool == 'windows' else int(found[1])
    return sizes


def job_pool(platform):
    """The queue a platform's cells wait in: one per `e2e run` of the golden (containers share one)."""
    return 'containers' if platform in P.CONTAINERS else platform


def browser_slots():
    from e2e.fixtures import hostbudget
    return hostbudget.browser_slots()


def signup_spacing():
    from e2e.fixtures import accounts
    return accounts.SIGNUP_SPACING


def simulate(cells, scenario, pools=None, spacing=None):
    """Wall time of running `cells` the way the runner does: longest first, a cell starts when its platform's job limit
    (scenario['by'], and scenario['total'] over all), the hosts of every pool it holds (`pools`) and the sign-in ramp
    allow. The ramp: sign-ups start `spacing` seconds apart (accounts.SIGNUP_SPACING), so a cell whose sign-up is the
    n-th cannot start before n x spacing; that is what keeps the sign-in routes under their 30/min limit.
    -> {'wall', 'ramp' (when the last cell started), 'peak' {pool: most held at once}}."""
    pools = pool_sizes() if pools is None else pools
    spacing = signup_spacing() if spacing is None else spacing
    running, tokens, peak, last_start = [], 0, {}, 0.0
    for cell in sorted(cells, key=lambda c: -c['seconds']):
        start = tokens * spacing
        tokens += cell['accounts']
        while True:
            live = [item for item in running if item[0] > start]
            busy = (scenario.get('total') and len(live) >= scenario['total']) or \
                len([item for item in live if item[1]['jobs'] == cell['jobs']]) >= scenario.get('by', {}).get(cell['jobs'], 1 << 30)
            full = any(sum(item[1]['hosts'].get(pool, 0) for item in live) + need > pools.get(pool, 1 << 30)
                       for pool, need in cell['hosts'].items())
            if not (busy or full) or not live:
                break
            start = min(item[0] for item in live)
        running.append((start + cell['seconds'], cell))
        last_start = max(last_start, start)
        for pool in cell['hosts']:
            held = sum(item[1]['hosts'].get(pool, 0) for item in running if item[0] > start >= item[0] - item[1]['seconds'])
            peak[pool] = max(peak.get(pool, 0), held)
    return {'wall': max((item[0] for item in running), default=0), 'ramp': last_start, 'peak': peak}


def scenarios(jobs=JOBS, by=None):
    """[(label, scenario)]: a total job count each, and the per-platform limits when given."""
    found = [(f'{n} jobs', {'total': n}) for n in jobs]
    if by:
        found.append(('per platform: ' + ', '.join(f'{name} {n}' for name, n in sorted(by.items())), {'by': dict(by)}))
    return found


def estimate(groups, own, jobs=JOBS, roots=None, data=None, by=None, pools=None, containers=False):
    """The plan's cost, grouped against today's mode for the same selection: one cell per row, platform and copy."""
    if data is None:
        try:
            from e2e.fixtures import durations
            data = durations.load()
        except (OSError, ValueError):
            data = None
    table = measured(roots)
    grouped_cells = [group_cost(group, table, data) for group in groups] + [own_cost(t, p, table, data, containers) for t, p, _ in own]
    todays = list(own)
    for group in groups:
        todays += [(test, group.platform, group.copy) for test in group.tests]
    today_cells = [own_cost(t, p, table, data) for t, p, _ in todays]
    wanted = scenarios(jobs, by)

    def total(cells):
        pool_seconds = {}
        for cell in cells:
            for name, count in cell['hosts'].items():
                pool_seconds[name] = pool_seconds.get(name, 0) + count * cell['seconds']
        runs = {label: simulate(cells, scenario, pools) for label, scenario in wanted}
        return {'cells': len(cells), 'accounts': sum(c['accounts'] for c in cells),
                'setup': sum(c['setup'] for c in cells),
                'installs': sum(c['installs'] for c in cells), 'host_seconds': pool_seconds, 'runs': runs,
                'longest': max((c['seconds'] for c in cells), default=0),
                'claims': {name: sum(c['hosts'].get(name, 0) for c in cells)
                           for name in sorted({n for c in cells for n in c['hosts']})}}
    return {'grouped': total(grouped_cells), 'today': total(today_cells), 'cells': grouped_cells,
            'labels': [label for label, _ in wanted]}


def over_limit(groups, own, cells, limit=3600):
    """[(label, minutes, why)] of every cell longer than `limit` seconds: a group that should be split, or the one row
    that makes the cell and cannot be."""
    found = []
    for group, cost in zip(groups, cells):
        if cost['seconds'] > limit:
            found.append((f'{group.name} {group.platform} #{group.copy}', cost['seconds'] / 60,
                          f'group of {len(group.tests)} rows: move rows to another group in plan.py'))
    for (test, platform, copy), cost in zip(own, cells[len(groups):]):
        if cost['seconds'] > limit:
            found.append((f'{test.id} {platform} #{copy}', cost['seconds'] / 60, f'one row, not split: {cost["why"]}'))
    return found


def compare(plain, with_boxes, jobs=JOBS, roots=None, by=None):
    """Lines: the grouped plan without and with `--containers`. plain, with_boxes: (groups, own) of group_cells."""
    one = estimate(*plain, jobs, roots, by=by)['grouped']
    two = estimate(*with_boxes, jobs, roots, by=by, containers=True)['grouped']
    sizes = pool_sizes()
    lines = ['', f'{"WITHOUT / WITH --containers":30}{"grouped":>12}{"+ containers":>14}']
    for label, key in (('cells', 'cells'), ('sign-ups (accounts)', 'accounts'), ('installs + pairings', 'installs')):
        lines.append(f'{label:30}{one[key]:>12}{two[key]:>14}')
    lines.append(f'{"host claims linux":30}{one["claims"]["linux"]:>12.1f}{two["claims"]["linux"]:>14.1f}')
    lines.append(f'{"host-hours linux":30}{one["host_seconds"]["linux"] / 3600:>12.1f}{two["host_seconds"]["linux"] / 3600:>14.1f}')
    lines.append(f'{"lower bound, linux (h)":30}{one["host_seconds"]["linux"] / 3600 / sizes["linux"]:>12.1f}'
                 f'{two["host_seconds"]["linux"] / 3600 / sizes["linux"]:>14.1f}')
    lines.append(f'{"setup, all cells (min)":30}{one["setup"] / 60:>12.0f}{two["setup"] / 60:>14.0f}')
    for label in one['runs']:
        lines.append(f'{"wall, " + label + " (h)":30}{one["runs"][label]["wall"] / 3600:>12.1f}{two["runs"][label]["wall"] / 3600:>14.1f}')
    return lines


def render(groups, own, jobs=JOBS, roots=None, by=None, containers=False):
    """The text `python3 -m e2e plan` prints."""
    from e2e.core import group as G
    result = estimate(groups, own, jobs, roots, by=by, containers=containers)
    cells = result['cells']
    longest_own = max((cost['seconds'] for cost in cells[len(groups):]), default=0)
    lines = ['GROUP CELLS (each: one sign-up, its rows\' machines paired once, one team if a row needs it, one browser '
             'runner; they run in parallel)']
    for group, cost in zip(groups, cells):
        wanted = G.setups(group.tests, group.platform)
        shared_ids = [t.id for t in group.tests if kind(t.id) == SHARED]
        last_ids = [t.id for t in group.tests if kind(t.id) == LAST]
        flag = '  <- longer than any cell of its own' if cost['seconds'] > longest_own > 0 else ''
        lines.append(f'  {group.name} {group.platform} #{group.copy}: {cost["seconds"] / 60:.0f} min '
                     f'(setup {cost["fixture"] / 60:.0f} + rows {cost["body"] / 60:.0f}); hosts '
                     + ', '.join(f'{name} {count}' for name, count in cost['hosts'].items())
                     + f'; machines {wanted["devices"] or "none"}{flag}')
        lines.append(f'      rows: {" ".join(shared_ids) or "-"}   then LAST: {" ".join(last_ids) or "-"}')
    lines.append('CELLS OF THEIR OWN (as today)')
    for (test, platform, copy), cost in zip(own, cells[len(groups):]):
        hosts = ', '.join(f'{name} {count}' for name, count in cost['hosts'].items()) or 'no host'
        lines.append(f'  {test.id} {platform} #{copy}: {cost["seconds"] / 60:.0f} min ({cost["source"]}); hosts {hosts}')
    over = over_limit(groups, own, cells)
    lines += ['', 'CELLS OVER 60 MIN' + ('' if over else ': none')]
    lines += [f'  {label}: {minutes:.0f} min; {why}' for label, minutes, why in over]
    today, grouped = result['today'], result['grouped']
    lines += ['', f'{"":30}{"today (a cell per row)":>24}{"grouped":>12}']
    for label, key in (('cells', 'cells'), ('sign-ups (accounts)', 'accounts'), ('installs + pairings', 'installs')):
        lines.append(f'{label:30}{today[key]:>24}{grouped[key]:>12}')
    for name in sorted(set(today['claims']) | set(grouped['claims'])):
        lines.append(f'{"host claims " + name:30}{today["claims"].get(name, 0):>24}{grouped["claims"].get(name, 0):>12}')
    for name in sorted(set(today['host_seconds']) | set(grouped['host_seconds'])):
        lines.append(f'{"host-hours " + name:30}{today["host_seconds"].get(name, 0) / 3600:>24.1f}'
                     f'{grouped["host_seconds"].get(name, 0) / 3600:>12.1f}')
    lines.append(f'{"longest cell (min)":30}{today["longest"] / 60:>24.0f}{grouped["longest"] / 60:>12.0f}')
    for label in result['labels']:
        lines.append(f'{"wall, " + label + " (h)":30}{today["runs"][label]["wall"] / 3600:>24.1f}'
                     f'{grouped["runs"][label]["wall"] / 3600:>12.1f}')
        lines.append(f'{"  last cell starts (min)":30}{today["runs"][label]["ramp"] / 60:>24.0f}'
                     f'{grouped["runs"][label]["ramp"] / 60:>12.0f}')
    spacing = signup_spacing()
    lines.append(f'sign-up ramp: {spacing:.0f} s between sign-ups (30/min sign-in limit, ~2 requests each): '
                 f'today {today["accounts"]} sign-ups = {today["accounts"] * spacing / 60:.0f} min, '
                 f'grouped {grouped["accounts"]} = {grouped["accounts"] * spacing / 60:.0f} min before the last cell can start.')
    sizes = pool_sizes()
    for name in sorted(set(today['host_seconds']) | set(grouped['host_seconds'])):
        lines.append(f'{"lower bound, " + name + " (h)":30}{today["host_seconds"].get(name, 0) / 3600 / sizes.get(name, 1):>24.1f}'
                     f'{grouped["host_seconds"].get(name, 0) / 3600 / sizes.get(name, 1):>12.1f}')
    lines.append('hosts per cell count a browser runner as 1/' + str(browser_slots()) + ' of a host (shared by that many cells).')
    lines.append('pools (hosts a cell holds): ' + ', '.join(f'{name} {count}' for name, count in sorted(pool_sizes().items()))
                 + '; peak held by the plan (grouped, first scenario): ' + ', '.join(
                     f'{name} {count}' for name, count in sorted(grouped['runs'][result['labels'][0]]['peak'].items())))
    lines.append(f'seconds per cell: the last golden\'s median per row ({", ".join(GOLDEN_RUNS)} run dirs), else '
                 f'durations.json p95, else half the row timeout. Grouped: the setup of the hungriest row once '
                 f'({SETUP_SHARE:.0%} of a row\'s time was setup in the audit) + each row\'s other {1 - SETUP_SHARE:.0%} '
                 f'(at least {MIN_BODY}s).')
    return '\n'.join(lines)
