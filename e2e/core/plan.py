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
import functools
import json
import math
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
    real: str = ''    # why the row keeps real Linux hosts when E2E_MODAL=1 makes every other Linux machine a Modal sandbox
    # (not docker, iptables, nft or the TLS rig: a privileged box runs them all, measured 2026-12-17, boxpool.sh)
    reboot: str = ''  # why the row needs hosts that come back after a reboot (fixtures/pool.py reboot hosts)
    once: str = ''    # why the row runs in one cell per run, whatever --copies (it disturbs shared infrastructure)


def shared(group, why, box='', real=''):
    return Row(SHARED, why, 0, group, box, real)


def last(group, order, why, box='', real=''):
    return Row(LAST, why, order, group, box, real)


def own(why, box='', real='', reboot='', once=''):
    return Row(OWN, why, 0, '', box, real, reboot, once)


ROWS = {
    'G-01': shared('web-pages', 'signs a second account up in a visitor browser of its own and deletes it after; no machine'),
    'G-02': last('web-account', 95, 'signs out: the server session the cell account\'s API copy shares ends, later API calls are 401'),
    'G-03': own('pb login on a fresh unpaired machine with two accounts, wrong-account approval', box="pb login --no-browser and the approval in a stock container, as G-07's user-foreground container does"),
    'G-04': own('Linux installer + pb setup on a fresh machine; uninstalled at its cleanup'),
    'G-05': own('macOS installer + pb setup + keychain on a fresh Mac; uninstalled at its cleanup'),
    'G-06': own('Windows installer + pb setup on a fresh host; uninstalled at its cleanup'),
    'G-07': own('stock containers without systemd: restarts the container, kill -9 of the daemon, foreign-owned inbox', box='it is the container row already; its containers can share hosts (density) instead of one host each'),
    'G-08': own('pairs fresh machines with one-shot tokens and asserts the account lists exactly one machine', box='pb pair with a token in a container: the row has a container branch (hostname, foreground daemon)'),
    'G-09': last('presence', 10, 'stops the observed machine (pb daemon stop, Windows OS stop); it is started again at the row\'s end'),
    'G-10': shared('presence', 'console terminal on a paired machine; sessions it opens are its own', box="terminal sessions over the daemon's websocket; no service manager involved"),
    'G-11': shared('presence', 'pb new/detach/attach on a paired machine; the session it leaves is its own', box='pb new/detach/attach is the daemon and a pty'),
    'G-12': shared('pair', 'takes the target offline for the offline-error step; brings it back at the row\'s end', box="exec output, exit code, stdin; the offline error is the server's presence, a stopped foreground daemon is as offline"),
    'G-13': last('pair', 30, 'rotates the target\'s sshd host keys and restarts its daemon; later rows must trust it anew'),
    'G-14': shared('publish', 'scp/sftp/rsync between two paired machines; removes the files it made', box='scp/sftp/rsync over the managed ssh path; sshsetup.py already sets sshd up in a stock container'),
    'G-15': shared('team', 'send/approve over the shared team and machines; shares and inbox policy only on its receiver', box='send/approve/decline between machines, as G-07 already proves in containers'),
    'G-16': shared('publish', 'pb tunnel <port> on a paired machine; Ctrl+C stops it, list agrees', box='a temporary tunnel is a local port and the edge'),
    'G-17': shared('publish', 'tunnel create and delete on a paired machine', box='a tunnel is a local port and the edge'),
    'G-18': shared('publish', 'temporary and lasting tunnel torn down in the row; a signed-out visitor and the owner in browsers', box='temporary and lasting tunnel as above; the visitors are browsers on the browser runner'),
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
    'G-32': own('network cuts, relay and edge failover on hosts placed in EU and US', real="hosts placed in the EU and the US (needs placed:2, claimed by name): Modal's region= option exists (docs/guide/region-selection) but the placed-host claim is not built on it yet"),
    'G-33': own('the published one-liner on a Mac/Windows host no pb was ever installed on; uninstalled at its end'),
    'G-34': own('recipe machines pulling a private GitHub config; two fresh machines, revoked at its end, no cell account', box="recipe machines pull a private config; no service manager involved"),
    'G-35': own('recipe env vault on a fresh target machine that ends uninstalled'),
    'G-36': last('team', 35, 'buys the cell team (shared with G-15) and member, shares the machine into it, sets a deny rule and tokens; the smoke restores the policy, the token holder ends signed out, the share is removed', box="private local access, policy and tokens on the daemon; no service manager involved"),
    'G-37': last('presence', 5, 'buys its own team for session sharing, revokes and pauses machines and services of its own throwaway containers, starts docker containers on the client host'),
    'G-39': own('buys its own teams, signs a second account in, enrolls containers and changes the smoke\'s SSO team (Require SSO, under a cross-copy lock): its README says OWN; its macOS cell runs only the keep-awake leg (one paired Mac, pmset checked), the rest is Linux-only'),
    'G-40': shared('pair', 'exec --timeout, Ctrl-C, a 30-minute command, pb ping and pb wait on the paired machines; its remote processes end with the row', box="exec timeout, Ctrl-C, long command, ping and wait are the daemon"),
    'G-42': own('signs a throwaway account up and deletes it; the shared account is only read'),
    'G-44': shared('pair', 'generates and sources completion scripts, reads machine names; installs only a missing bash-completion package', box="completion scripts and machine names"),
    'G-45': own('cuts the network of its two machines (the client for a 5 minute blip and a refused-relay window, the target for UDP): its README says OWN', real="its refused-relay window cuts by systemd unit, which net_blip.py refuses inside a container"),
    'G-46': own('cuts the API addresses on its own hosts and drives its own paired containers'),
    'G-47': own('restarts the daemon and reboots its own claimed hosts (sudo -n systemctl reboot / shutdown -r now, Windows reboot); sleep/wake is a recorded SKIP; a rebooted host is no fixture for another row', real="a real reboot: on a Modal Linux host `systemctl reboot` neither changed the boot id nor brought ssh back within 185 s (measured 2026-12-03); the harness cannot reboot a sandbox's kernel",
                 reboot='a rebooted pool runner never comes back (its GitHub job ends); Azure VMs tagged reboot do (Linux 3/3 on 2026-12-08)'),
    'G-48': own('plan limits on a throwaway account of its own: refuses oversized transfers and bursts that block sign-in from the host network for about a minute; free_plan.py refuses an account that bought seats', real="its sign-in burst gets the egress address refused for about a minute, which every container on the host shares"),
    'G-51': own('buys, cancels and removes seats on throwaway accounts of its own with fixture containers on the Linux host'),
    'G-52': last('pair', 25, 'logout, pb switch, an interrupted pb setup and pb reset then pb pair: signs the shared machine out and re-pairs it (proven enrolled in cleanup), so G-13 stays the last of the cell'),
    'G-54': shared('pair', 'reads the CLI against the reference pages and runs refusals; the offline machine step restores the target in cleanup', box="reads the CLI against the reference pages and runs refusals"),
    'G-58': own('restarts the edge container the browser terminal goes through on the real stack; needs account, a paired machine and a browser like G-10',
                once='restarts a production edge: the coordinator authorized one restart per E2E run, not one per copy'),
    'G-59': own('runs mitmproxy, OS proxy and firewall drop rig on a fresh host with a Linux outside peer'),
    'G-57': own('buys its own paid team (Stripe sandbox) for the team bucket, then cancels the plan at once: the plan loss ends the account fixture, split from G-31 so G-31 stays under 30 minutes', box="the owner machine does plain pb operations; the bucket is on its own fixture host"),
    'G-60': own('drops DNS port 53 on its own Linux host (nft) and restarts the daemon there: the kept verified address must carry it'),
    'G-61': own('buys its own team and S3 fixture store for a stored send to an offline teammate; sabotage blocks the bucket address on the sender host'),
    'G-62': own('cuts one release-region edge off the control server for 100 s (tagged DROP rules in its container namespace, dead-man timed)',
                once='cuts one test-environment edge off control once per run, not one per copy'),
    'G-63': own('holds idle public/TLS/private streams against edges that must run the 120 s idle limit; needs two paired machines (origin and pb access client)'),
    'G-64': own('sets and clears the client update floor on the configured test environment through the operator API; installs the previous official release and needs a dev build as the custom machine'),
}


def copies_of(test_id, copies):
    """How many copies of a row a plan of `copies` runs: one for a row that may run once per run (Row.once)."""
    return 1 if ROWS.get(test_id, Row('', '')).once else copies


def machine_kind(ids):
    """What the Linux machines of a cell running these rows can be: 'real' hosts, 'plain' containers without systemd
    (every row says its checks are the same there: Row.box), else 'systemd' containers."""
    rows = [ROWS.get(i, Row('', '')) for i in ids]
    if any(row.real for row in rows):
        return 'real'
    return 'plain' if all(row.box for row in rows) else 'systemd'


PLACEMENTS = {'plain': 'unprivileged container', 'systemd': 'privileged container', 'real': 'real host'}


def placement(ids, platform):
    """Where a cell of these rows on `platform` puts its Linux machines (user rule 2026-12-17): an unprivileged container
    when every row says its checks are the same there (Row.box), a real host only for a row that says why it cannot run in
    any container (Row.real: a reboot, the kernel's network stack, systemd as PID 1, real hardware, a place), else a
    privileged (systemd) container. A Mac or Windows cell is on its own runner."""
    if platform in (P.MACOS, P.WINDOWS):
        return 'runner'
    return machine_kind(ids) if packs() else 'real'


def placement_counts(groups, own):
    """{placement: cells} of a plan."""
    counts = {}
    for key in [placement(group.ids, group.platform) for group in groups] + [placement([t.id], p) for t, p, _ in own]:
        counts[key] = counts.get(key, 0) + 1
    return counts


def cell_env(ids):
    """What the runner tells a cell about its machines. E2E_PACK=0: every Linux machine is a whole host, as before.
    E2E_REBOOT_HOSTS=1: a row of the cell reboots its hosts, so it claims only reboot hosts (fixtures/pool.py)."""
    kind = machine_kind(ids)
    reboot = {'E2E_REBOOT_HOSTS': '1'} if any(ROWS.get(i, Row('', '')).reboot for i in ids) else {}
    if kind == 'real' or not packs():
        return dict(real_env(ids), E2E_MACHINES='', **reboot)
    return {'E2E_MACHINES': kind, **reboot}


def packs():
    return os.environ.get('E2E_PACK') != '0'


def real_env(ids):
    """The environment of a cell running these rows: E2E_REAL_HOSTS=1 when one of them needs a real machine, so that
    fixtures/pool.py never offers it a box (tools/device-smoke/boxpool.sh)."""
    return {'E2E_REAL_HOSTS': '1'} if any(ROWS.get(i, Row('', '')).real for i in ids) else {}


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
        if kind(test_id) == OWN:
            raise ValueError(f'{test_id} is OWN: it runs in a cell of its own')
        if kind(test_id) == LAST:
            seen_last = seen_last or test_id
        elif seen_last:
            raise ValueError(f'{test_id} is {kind(test_id)} but follows {seen_last}, which is LAST: LAST rows end the cell')
    return list(ids)



# `plan --modal`: a box cell's machines are Modal sandboxes (fixtures/modal_host.py), one each, not containers on a pool
# host. The workspace's concurrent-container limit is their pool: 250, measured on 2026-12-02 (Starter plan documents 100).
MODAL = False
MODAL_SLOTS = int(os.environ.get('E2E_MODAL_SLOTS') or 250)

GROUPED = P.HOSTS + (P.WEB,)  # the platforms a group cell exists for; a stock-image container row is a cell of its own


@dataclasses.dataclass(frozen=True)
class Group:
    """One grouped cell: the rows (Test objects, in the order they run) of one named group, platform and copy."""
    name: str
    platform: str
    copy: int
    tests: tuple
    box: bool = False  # its machines are containers without systemd (every row says so: Row.box)

    @property
    def ids(self):
        return [test.id for test in self.tests]


def cut(rows, platform, limit):
    """[rows] of a group: whole, or split into cells of at most `limit` seconds. Parts after the first are named by the
    number: `name-2`, ..."""
    if not rows:
        return []
    return [rows] if not limit else pack(rows, platform, limit, measured())


def group_cells(tests, ids=None, platforms=None, copies=3, containers=False, limit=None):
    """([Group], [(Test, platform, copy)]): the group cells (one per group name, platform and copy) and the cells of
    their own (OWN rows, container rows) of the selection. The same selection rules as runner.plan: an unknown id or an
    empty selection is an error. `containers`: on Linux (and the web cells, whose machines are Linux), the rows whose
    Row.box says their checks are the same in a container run in a `<name>-box` cell of their own, and the rows whose
    Row.real says why they need a real host in a `<name>-real` one, so that no row is placed heavier than it needs
    because of a row it shares a group with (placement()).
    `limit`: seconds; a group whose cell would take longer is split into `<name>`, `<name>-2`, ... (pack()), each with its
    own sign-up and machines."""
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
        boxed, real = {}, {}
        if containers and platform in (P.LINUX, P.WEB):
            for name in list(named):
                real[name] = [t for t in named[name] if ROWS[t.id].real]
                boxed[name] = [t for t in named[name] if ROWS[t.id].box and not ROWS[t.id].real]
                named[name] = [t for t in named[name] if not ROWS[t.id].box and not ROWS[t.id].real]
        parts = []  # (name, rows, box)
        for name in sorted(named):
            parts += [(name if n == 1 else f'{name}-{n}', rows, False) for n, rows in enumerate(cut(named[name], platform, limit), 1)]
        for name in sorted(boxed):
            parts += [(f'{name}-box' if n == 1 else f'{name}-box-{n}', rows, True)
                      for n, rows in enumerate(cut(boxed[name], platform, limit), 1)]
        for name in sorted(real):
            parts += [(f'{name}-real' if n == 1 else f'{name}-real-{n}', rows, False)
                      for n, rows in enumerate(cut(real[name], platform, limit), 1)]
        for copy in range(1, copies + 1):
            for name, rows, box in parts:
                cells.append(Group(name, platform, copy, tuple(by_id[i] for i in order_rows(t.id for t in rows)), box))
            grouped = {test.id for rows in [*named.values(), *boxed.values(), *real.values()] for test in rows}
            own += [(test, platform, copy) for test in here if test.id not in grouped and copy <= copies_of(test.id, copies)]
    if not cells and not own:
        raise ValueError('the selection has no cells')
    return cells, own


# ---- what a plan costs ---------------------------------------------------------------------------------------------
# From the measured step times (e2e/fixtures/steps.json, `python3 -m e2e.tools.measure_steps`), not from cell totals: those
# are mostly queueing for runners, sign-in slots and the account's deletion (golden-gaps/TIMINGS.md). With a warm pool a
# claim costs nothing; what is left of a cell is its sign-up, installs and pairings, its rows' own steps, and a cleanup of
# about two minutes once the account's deletion is off the critical path (branch e2e-teardown).
STEPS = Path(__file__).resolve().parents[1] / 'fixtures' / 'steps.json'
CLEANUP = 120         # seconds per cell
BROWSER_PREP = 60     # the browser runner's Playwright, once per cell that has an account
TEAM_SETUP = 300      # a paid team through Stripe's test Checkout, once per cell whose rows need one
FALLBACK_STEPS = 0.10  # a row never measured: a tenth of its last golden cell (steps were 30 of 291 minutes), else timeout / 10
LIMIT = 30 * 60       # no cell longer than this: a group is split into cells that each fit
WARN = 25 * 60
GOLDEN_RUNS = ('mac', 'windows', 'linux', 'containers', 'held25', 'rr-web', 'rr-mac')  # run dirs of the last golden
JOBS = ()


def last_golden_roots():
    root = Path(os.environ.get('E2E_RUNS', Path.home() / 'e2e-runs')) / 'confirm'
    return [root / name for name in GOLDEN_RUNS]


def measured(roots=None):
    """{(id, platform): (seconds, where from)} of whole cells from the results.json of the last golden's run dirs (the
    median of the PASS cells, else of the FAIL ones): only the fallback for a row with no measured steps."""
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


@functools.lru_cache(maxsize=1)
def step_times():
    """steps.json, or the numbers TIMINGS.md measured when the file is not there."""
    try:
        return json.loads(STEPS.read_text())
    except (OSError, ValueError):
        return {'rows': {}, 'signup': 51, 'login': 4, 'install': {'linux': 90, 'macos': 77, 'windows': 132}}


def row_steps(test, platform, table=None):
    """(seconds the row's own steps take, where the number comes from)."""
    rows = step_times()['rows']
    if f'{test.id}/{platform}' in rows:
        return rows[f'{test.id}/{platform}']['steps'], 'measured steps'
    other = [found['steps'] for key, found in rows.items() if key.split('/')[0] == test.id]
    if other:
        return statistics.median(other), 'measured steps of another platform'
    if table and (test.id, platform) in table:
        return table[(test.id, platform)][0] * FALLBACK_STEPS, 'a tenth of its last golden cell'
    return test.timeout * FALLBACK_STEPS, 'a tenth of its timeout (never run)'


def fixture_seconds(wanted, team=False):
    """The setup a cell pays once: sign-up and browser, then each machine's install and login one after the other, and
    the team. `wanted`: group.setups()."""
    data = step_times()
    seconds = (data['signup'] + BROWSER_PREP) if wanted['account'] else 0
    for platform, count in wanted['devices'].items():
        seconds += count * (data['install'].get(platform, 90) + data['login'])
    return seconds + (TEAM_SETUP if team else 0)


def cell_parts(tests, platform, table=None):
    """(fixture, steps, cleanup) seconds of one cell of these rows on this platform."""
    from e2e.core import group as G
    wanted = G.setups(tests, platform)
    steps = sum(row_steps(test, platform, table)[0] for test in tests)
    return fixture_seconds(wanted, any('team' in test.needs for test in tests)), steps, CLEANUP


def pack(tests, platform, limit=LIMIT, table=None):
    """The rows of one group split into cells that each take `limit` seconds or less, sharing nothing but the group's
    name: first fit by decreasing steps. A row that does not fit alone is a cell of its own."""
    bins = []
    for test in sorted(tests, key=lambda t: (-row_steps(t, platform, table)[0], t.id)):
        for rows in bins:
            if sum(cell_parts(rows + [test], platform, table)) <= limit:
                rows.append(test)
                break
        else:
            bins.append([test])
    return sorted(([t for i in order_rows(t.id for t in rows) for t in rows if t.id == i] for rows in bins),
                  key=lambda rows: rows[0].id)


def machine_hosts(devices, ids, platform):
    """Linux hosts that `devices` machines of a cell running these rows hold: whole ones, or their share of the pack
    hosts they sit on (hostbudget.pack_units, a systemd container weighing more than a plain one)."""
    from e2e.fixtures import hostbudget
    kind = machine_kind(ids)
    if kind == 'real' or not packs():
        return devices
    weight = 1 if platform in P.CONTAINERS else hostbudget.UNITS[kind]
    return devices * weight / hostbudget.pack_units()


def hosts_of(test, platform):
    """{pool: hosts} a cell of the row holds all the time: Linux (devices, the browser runner's share), the Mac or Windows
    host when the row claims one (the platform's machine is one of the devices), and `browser`: that share alone, which
    the runner's browser hosts (E2E_BROWSER_SLOTS cells each) are limited in."""
    from e2e.fixtures import hostbudget
    browser = int(hostbudget.wants_browser(test)) / hostbudget.browser_slots()
    devices = hostbudget.linux_need(test, platform) - int(hostbudget.wants_browser(test))
    modal = MODAL and platform != P.ALPINE and not ROWS.get(test.id, Row('', '')).real
    pools = {'linux': (0 if modal else machine_hosts(devices, [test.id], platform)) + browser, 'browser': browser}
    if modal and devices:  # E2E_MODAL=1: every Linux machine is a Modal sandbox, a Mac's or Windows host's peer too
        pools['modal'] = devices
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


def job_pool(platform):
    """The queue a platform's cells wait in: one per `e2e run` of the golden (containers share one)."""
    return 'containers' if platform in P.CONTAINERS else platform


def own_cost(test, platform, table=None, data=None):
    fixture, steps, cleanup = cell_parts([test], platform, table)
    return {'seconds': fixture + steps + cleanup, 'fixture': fixture, 'steps': steps, 'setup': fixture,
            'hosts': hosts_of(test, platform), 'source': row_steps(test, platform, table)[1],
            'accounts': accounts_of(test), 'installs': installs_of(test), 'jobs': job_pool(platform),
            'label': f'{test.id} {platform}', 'why': ROWS[test.id].why if test.id in ROWS else ''}


def group_cost(group, table=None, data=None):
    """What one group cell costs: its fixture once, then every row's steps, then the cleanup."""
    from e2e.core import group as G
    from e2e.fixtures import hostbudget
    fixture, steps, cleanup = cell_parts(list(group.tests), group.platform, table)
    wanted = G.setups(group.tests, group.platform)
    machines = sum(wanted['devices'].values())
    share = int(wanted['account']) / hostbudget.browser_slots()
    peers = machines - (1 if group.platform in (P.MACOS, P.WINDOWS) and machines else 0)
    modal = MODAL and group.platform != P.ALPINE and not any(test.id in ROWS and ROWS[test.id].real for test in group.tests)
    linux = (0 if modal else machine_hosts(peers, group.ids, group.platform)) + share
    hosts = {'linux': linux, 'browser': share}
    if modal and peers:
        hosts['modal'] = peers
    if group.platform in (P.MACOS, P.WINDOWS) and machines:
        hosts[group.platform] = 1
    return {'seconds': fixture + steps + cleanup, 'fixture': fixture, 'steps': steps, 'setup': fixture,
            'hosts': {k: v for k, v in hosts.items() if v}, 'source': 'measured steps', 'jobs': job_pool(group.platform),
            'accounts': max((accounts_of(t) for t in group.tests), default=0), 'installs': machines,
            'label': f'{group.name} {group.platform}', 'why': ''}


POOL_SCRIPTS = {'linux': (f'{P.LINUX_POOL}.sh', r'^MAX=(\d+)'), 'macos': ('macpool.sh', r'^MAX=(\d+)'),
                'windows': ('winpool.sh', r'^SLOTS=\(([\d ]+)\)')}
# when a script cannot be read (macpool.sh and winpool.sh are not in this checkout): Linux and Windows as the scripts said
# on 2026-12-03; macOS is what the two GitHub accounts run at once (5 macOS jobs each), not macpool.sh's 30 slots
POOL_DEFAULT = {'linux': 60, 'macos': 10, 'windows': 30}
# Pool hosts that serve browser runners at once (TIMINGS.md: the board showed about 24 in use)
BROWSER_HOSTS = int(os.environ.get('E2E_BROWSER_HOSTS') or 24)


def pool_sizes():
    """{pool: machines} from the pool scripts' own limits (tools/device-smoke/*pool.sh: MAX, or the slot list): what the
    pool can hold, not what is up now. Nothing about which hosts exist is read or printed."""
    import re
    from e2e.core import config
    sizes = dict(POOL_DEFAULT, browser=BROWSER_HOSTS, modal=MODAL_SLOTS)
    for pool, (name, pattern) in POOL_SCRIPTS.items():
        try:
            found = re.search(pattern, (config.DEVICE_SMOKE / name).read_text(), re.MULTILINE)
        except OSError:
            continue
        if found:
            sizes[pool] = len(found[1].split()) if ' ' in found[1] or pool == 'windows' else int(found[1])
    return sizes


def browser_slots():
    from e2e.fixtures import hostbudget
    return hostbudget.browser_slots()


def signup_spacing():
    from e2e.fixtures import accounts
    return accounts.SIGNUP_SPACING


# {pool: (seconds a host serves once up, seconds a (re)started host takes to come up)}. circlepool: CircleCI ends a job
# at 60 min, and its jobs queued behind lane CI 17.3 min median (p90 29.8) on 2026-12-17 (the org's 30 jobs are shared),
# then ~3 min until the tunnel is up. GitHub pools: jobs started 1-5 s after dispatch (12-16/17 runs), ~3 min runner set-up
# (not measured), each job asked for what the run still needs plus a margin (poolwatch.run_hours), at most 5 h: modelled
# at that most, which a run of the plan's length never reaches.
LEASES = {'circlepool': (57 * 60, 20 * 60), 'linuxpool': (5 * 3600, 3 * 60), 'macpool': (5 * 3600, 3 * 60),
          'winpool': (5 * 3600, 3 * 60)}
LEASE_MARGIN = 300  # group.GROUP_MARGIN: a cell starts only on a host that outlives it by this much


def leases():
    """{pool_sizes() key: (life, delay, take)} of the pools this run uses; take: the least lease a cell is given a host with
    (poolwatch.take_left), and below which a free host is ended."""
    from e2e.fixtures import poolwatch
    return {key: LEASES[name] + (poolwatch.take_left(f'{name}-1'),) for name, key in POOL_KEYS.items() if name in LEASES}


class Hosts:
    """One pool's `size` slots as poolwatch keeps them (no warm pool): a slot's host is up `delay` after it is started,
    gives cells hosts while it has `take` lease left and the cell plus LEASE_MARGIN fit in it, and is ended once below
    `take` and free (at its death at the latest); the slot's next host is up `delay` later. A cell holds its share of hosts
    (packing) for its whole length."""

    def __init__(self, size, life, delay, take):
        self.life, self.delay, self.take = life, delay, take
        self.slots = [[] for _ in range(int(size))]  # per slot: its hosts in order, each [up, [(start, end, share)]]

    def ended(self, host):
        up, held = host
        return min(up + self.life, max([up + self.life - self.take] + [end for _, end, _ in held]))

    def host(self, slot, at):
        """(index, host) of `slot` serving at `at`, or (index, None) before that host is up; the slot's next hosts are
        started as the earlier ones end."""
        hosts = self.slots[slot]
        if not hosts:
            hosts.append([self.delay, []])
        for index, host in enumerate(hosts):
            if at < host[0]:
                return index, None
            if at < self.ended(host):
                return index, host
            if index == len(hosts) - 1:
                hosts.append([self.ended(host) + self.delay, []])
        return len(hosts) - 1, None

    def fits(self, slot, start, end):
        """The load of the slot's host over [start, end), or None when that host cannot take the cell."""
        index, host = self.host(slot, start)
        if host is None:
            return None
        up, held = host
        long = end - start + LEASE_MARGIN > self.life  # longer than any host lives (LIMIT and the leases disagree): a fresh one
        if (start - up > 0 if long else up + self.life - start < self.take or end + LEASE_MARGIN > up + self.life):
            return None
        if index < len(self.slots[slot]) - 1 and end > self.ended(host):
            return None  # the slot's next host is already planned from this one's end
        points = [start] + [s for s, _, _ in held if start < s < end]
        return host, max(sum(share for s, e, share in held if s <= point < e) for point in points)

    def place(self, start, seconds, need):
        """Hold `need` hosts for [start, start + seconds) -> what it holds [(held list, item)], or None when they are not
        there then."""
        end = start + seconds
        found = [(slot, self.fits(slot, start, end)) for slot in range(len(self.slots))]
        found = [(host, load) for _, fit in found if fit for host, load in [fit]]
        whole, part = int(need + 1e-9), need - int(need + 1e-9)
        idle = [host for host, load in found if load < 1e-9][:whole]
        if len(idle) < whole:
            return None
        picks = [(host, 1.0) for host in idle]
        if part > 1e-9:
            shared = [(host, load) for host, load in found if all(host is not h for h in idle) and load + part <= 1 + 1e-9]
            if not shared:
                return None
            picks.append((max(shared, key=lambda item: item[1])[0], part))  # the fullest host it fits on
        taken = [(host[1], (start, end, share)) for host, share in picks]
        for held, item in taken:
            held.append(item)
        return taken

    def next_change(self, after):
        """The first time after `after` a host comes up or a held share ends."""
        for slot in range(len(self.slots)):
            self.host(slot, after)
        found = [host[0] for hosts in self.slots for host in hosts if host[0] > after]
        found += [end for hosts in self.slots for host in hosts for _, end, _ in host[1] if end > after]
        return min(found, default=after + self.delay)


def simulate(cells, scenario, pools=None, spacing=None, terms=None):
    """Wall time of running `cells` the way the runner does: longest first, a cell starts when its platform's job limit
    (scenario['by'], and scenario['total'] over all), the hosts of every pool it holds (`pools`) and the sign-in ramp
    allow. The ramp is per egress address, as accounts._space_out paces it: each host of a pool is its own address, so a
    pool of k hosts takes k sign-ups per `spacing` seconds (accounts.SIGNUP_SPACING) and the n-th sign-up of a platform
    cannot start before (n // k) x spacing; hosts shared behind one address are a smaller `pools` entry. A platform
    without a pool entry is one address. A pool with lease `terms` ({pool: (life, delay, take)}, default leases()) is Hosts:
    no host before its first one is up, and none for a cell it would not outlive.
    -> {'wall', 'ramp' (when the last cell started), 'peak' {pool: most held at once}}."""
    pools = pool_sizes() if pools is None else pools
    spacing = signup_spacing() if spacing is None else spacing
    terms = leases() if terms is None else terms
    hosts = {pool: Hosts(pools[pool], *term) for pool, term in terms.items() if pool in pools}
    running, tokens, peak, last_start = [], {}, {}, 0.0
    for cell in sorted(cells, key=lambda c: -c['seconds']):
        taken = tokens.get(cell['jobs'], 0)
        # shortcut: containers are counted as one address per sandbox (modal) or per Linux host, whatever their density; upgrade when measured
        addresses = pools.get(cell['jobs']) or pools.get('modal' if MODAL else 'linux', 1)
        start = (taken // max(1, int(addresses))) * spacing
        tokens[cell['jobs']] = taken + cell['accounts']
        while True:
            live = [item for item in running if item[0] > start]
            busy = (scenario.get('total') and len(live) >= scenario['total']) or \
                len([item for item in live if item[1]['jobs'] == cell['jobs']]) >= scenario.get('by', {}).get(cell['jobs'], 1 << 30)
            full = any(sum(item[1]['hosts'].get(pool, 0) for item in live) + need > pools.get(pool, 1 << 30)
                       for pool, need in cell['hosts'].items() if pool not in hosts)
            if not (busy or full) and leased(hosts, cell, start):
                break
            if not live and not (busy or full):
                start = min(hosts[pool].next_change(start) for pool in cell['hosts'] if pool in hosts)
                continue
            if not live:
                break
            start = min([item[0] for item in live] + [hosts[pool].next_change(start) for pool in cell['hosts'] if pool in hosts])
        running.append((start + cell['seconds'], cell))
        last_start = max(last_start, start)
        for pool in cell['hosts']:
            held = sum(item[1]['hosts'].get(pool, 0) for item in running if item[0] > start >= item[0] - item[1]['seconds'])
            peak[pool] = max(peak.get(pool, 0), held)
    return {'wall': max((item[0] for item in running), default=0), 'ramp': last_start, 'peak': peak}


def leased(hosts, cell, start):
    """Whether every leased pool of `cell` has its hosts at `start` (and then holds them), all or none."""
    taken = []
    for pool, need in cell['hosts'].items():
        if pool in hosts and need > 1e-9:
            # shortcut: a cell wanting more hosts than the pool has takes all of them (the run could not start it at all)
            held = hosts[pool].place(start, cell['seconds'], min(need, len(hosts[pool].slots)))
            if held is None:
                for where, item in taken:  # from the very host it went on: an equal item of another cell stays
                    where.remove(item)
                return False
            taken += held
    return True


def first_costs(cells, count, table=None):
    """The cost of each of the first `count` cells of a run (the order of runner.plan_grouped)."""
    return [group_cost(cell, table) if isinstance(cell, Group) else own_cost(cell[0], cell[1], table) for cell in cells[:count]]


POOL_KEYS = {P.LINUX_POOL: 'linux', 'macpool': 'macos', 'winpool': 'windows'}  # pool name -> its key in pool_sizes()


def wave(cells, count, table=None):
    """{pool name: hosts} the first `count` cells of a run hold at once: what `e2e run --preclaim` claims before the
    first cell starts (fixtures/warm.py), and what a run keeps started (fixtures/poolwatch.py). A browser runner is a
    Linux host."""
    names = {key: name for name, key in POOL_KEYS.items()}
    held, browsers = {}, 0
    for cost in first_costs(cells, count, table):
        share = cost['hosts'].get('browser', 0)
        browsers += share
        for key, need in cost['hosts'].items():
            if key in names:
                held[names[key]] = held.get(names[key], 0) + need - (share if key == 'linux' else 0)
    # browser hosts and the machines' hosts are locked apart, so each is rounded up by itself
    if browsers:
        held[P.LINUX_POOL] = math.ceil(held.get(P.LINUX_POOL, 0) - 1e-9) + math.ceil(browsers - 1e-9)
    return {name: math.ceil(need - 1e-9) for name, need in held.items() if need > 1e-9}


def wants_browser(cells, count, table=None):
    """Whether any of the first `count` cells opens a browser runner (`e2e run --preclaim` then prewarms Playwright)."""
    return any(cost['hosts'].get('browser') for cost in first_costs(cells, count, table))


def scenarios(jobs=JOBS, by=None):
    """[(label, scenario)]: the real pools alone, then a total job count each, and the per-platform limits when given."""
    found = [('real pools', {})] + [(f'{n} jobs', {'total': n}) for n in jobs]
    if by:
        found.append(('per platform: ' + ', '.join(f'{name} {n}' for name, n in sorted(by.items())), {'by': dict(by)}))
    return found


def estimate(groups, own, jobs=JOBS, roots=None, data=None, by=None, pools=None):
    """The plan's cost, grouped against today's mode for the same selection: one cell per row, platform and copy."""
    table = measured(roots)
    grouped_cells = [group_cost(group, table) for group in groups] + [own_cost(t, p, table, None) for t, p, _ in own]
    todays = list(own)
    for group in groups:
        todays += [(test, group.platform, group.copy) for test in group.tests]
    today_cells = [own_cost(t, p, table) for t, p, _ in todays]
    wanted = scenarios(jobs, by)
    sizes = pool_sizes() if pools is None else pools

    def total(cells):
        pool_seconds = {}
        for cell in cells:
            for name, count in cell['hosts'].items():
                pool_seconds[name] = pool_seconds.get(name, 0) + count * cell['seconds']
        runs = {label: simulate(cells, scenario, sizes) for label, scenario in wanted}
        return {'cells': len(cells), 'accounts': sum(c['accounts'] for c in cells),
                'setup': sum(c['setup'] for c in cells),
                'installs': sum(c['installs'] for c in cells), 'host_seconds': pool_seconds, 'runs': runs,
                'longest': max((c['seconds'] for c in cells), default=0),
                'bounds': {name: seconds / sizes[name] for name, seconds in pool_seconds.items() if name in sizes},
                'claims': {name: sum(c['hosts'].get(name, 0) for c in cells)
                           for name in sorted({n for c in cells for n in c['hosts']})}}
    return {'grouped': total(grouped_cells), 'today': total(today_cells), 'cells': grouped_cells,
            'labels': [label for label, _ in wanted]}


def cells_over(groups, own, cells, floor):
    """[(label, seconds, why)] of every cell longer than `floor` seconds, longest first. A cell of one row says what it is
    made of: that is the row that cannot fit."""
    named = [(f'{g.name} {g.platform} #{g.copy}', list(g.tests)) for g in groups] + \
        [(f'{t.id} {p} #{c}', [t]) for t, p, c in own]
    found = []
    for (label, tests), cost in zip(named, cells):
        if cost['seconds'] > floor:
            platform = label.split()[1]
            parts = cell_parts(tests, platform)
            why = (f'one row: setup {parts[0] / 60:.0f} + steps {parts[1] / 60:.0f} + cleanup {parts[2] / 60:.0f} min; '
                   f'{cost["why"]}') if len(tests) == 1 else f'{len(tests)} rows: split the group'
            found.append((label, cost['seconds'], why))
    return sorted(found, key=lambda item: -item[1])


def limiting(result, label):
    """Which resource sets the wall time of a scenario: the pool whose host-seconds / size is largest, or the ramp."""
    run, bounds = result['grouped']['runs'][label], result['grouped']['bounds']
    name, seconds = max(bounds.items(), key=lambda item: item[1])
    ramp = run['ramp']
    return name, seconds, ramp, run['wall']


def render(groups, own, jobs=JOBS, roots=None, by=None):
    """The text `python3 -m e2e plan` prints."""
    from e2e.core import group as G
    result = estimate(groups, own, jobs, roots, by=by)
    cells = result['cells']
    lines = [f'GROUP CELLS (each: one sign-up, its rows\' machines paired once, one team if a row needs it, one browser '
             f'runner; at most {LIMIT // 60} min)']
    for group, cost in zip(groups, cells):
        wanted = G.setups(group.tests, group.platform)
        shared_ids = [t.id for t in group.tests if kind(t.id) == SHARED]
        last_ids = [t.id for t in group.tests if kind(t.id) == LAST]
        lines.append(f'  {group.name} {group.platform} #{group.copy}: {cost["seconds"] / 60:.0f} min '
                     f'(setup {cost["fixture"] / 60:.1f} + steps {cost["steps"] / 60:.1f} + cleanup {CLEANUP / 60:.0f}); hosts '
                     + ', '.join(f'{name} {count:g}' for name, count in cost['hosts'].items() if name != 'browser')
                     + f'; machines {wanted["devices"] or "none"}')
        lines.append(f'      rows: {" ".join(shared_ids) or "-"}   then LAST: {" ".join(last_ids) or "-"}')
    lines.append('CELLS OF THEIR OWN (as today)')
    for (test, platform, copy), cost in zip(own, cells[len(groups):]):
        hosts = ', '.join(f'{name} {count:g}' for name, count in cost['hosts'].items() if name != 'browser') or 'no host'
        lines.append(f'  {test.id} {platform} #{copy}: {cost["seconds"] / 60:.0f} min '
                     f'(setup {cost["fixture"] / 60:.1f} + steps {cost["steps"] / 60:.1f} + cleanup {CLEANUP / 60:.0f}); hosts {hosts}')
    near = cells_over(groups, own, cells, WARN)
    lines += ['', f'CELLS OVER {WARN // 60} MIN' + ('' if near else ': none')]
    lines += [f'  {label}: {seconds / 60:.0f} min{"  (over " + str(LIMIT // 60) + ")" if seconds > LIMIT else ""}'
              for label, seconds, _ in near]
    cannot = [item for item in near if item[1] > LIMIT]
    lines += ['', f'CELLS THAT CANNOT FIT {LIMIT // 60} MIN' + ('' if cannot else ': none')]
    lines += [f'  {label}: {seconds / 60:.0f} min; {why}' for label, seconds, why in cannot]
    counts = placement_counts(groups, own)
    lines += ['', 'PLACEMENT (cells; Linux machines: unprivileged container, else privileged, else a real host with its reason)']
    lines += [f'  {dict(PLACEMENTS, runner="macOS or Windows runner")[key]}: {counts[key]}'
              for key in ('plain', 'systemd', 'real', 'runner') if key in counts]
    lines += [f'    real host: {test_id}: {ROWS[test_id].real}'
              for test_id in sorted({i for group in groups for i in group.ids} | {t.id for t, _, _ in own})
              if ROWS.get(test_id, Row('', '')).real]
    today, grouped = result['today'], result['grouped']
    lines += ['', f'{"":30}{"today (a cell per row)":>24}{"grouped":>12}']
    for label, key in (('cells', 'cells'), ('sign-ups (accounts)', 'accounts'), ('installs + pairings', 'installs')):
        lines.append(f'{label:30}{today[key]:>24}{grouped[key]:>12}')
    for name in sorted(set(today['host_seconds']) | set(grouped['host_seconds'])):
        lines.append(f'{"host-hours " + name:30}{today["host_seconds"].get(name, 0) / 3600:>24.1f}'
                     f'{grouped["host_seconds"].get(name, 0) / 3600:>12.1f}')
    lines.append(f'{"longest cell (min)":30}{today["longest"] / 60:>24.0f}{grouped["longest"] / 60:>12.0f}')
    for label in result['labels']:
        lines.append(f'{"wall, " + label + " (min)":30}{today["runs"][label]["wall"] / 60:>24.0f}'
                     f'{grouped["runs"][label]["wall"] / 60:>12.0f}')
        lines.append(f'{"  last cell starts (min)":30}{today["runs"][label]["ramp"] / 60:>24.0f}'
                     f'{grouped["runs"][label]["ramp"] / 60:>12.0f}')
    sizes = pool_sizes()
    for name in sorted(grouped['bounds']):
        lines.append(f'{"lower bound, " + name + " (min)":30}{today["bounds"].get(name, 0) / 60:>24.0f}'
                     f'{grouped["bounds"][name] / 60:>12.0f}   (host-minutes / {sizes[name]:g})')
    first = result['labels'][0]
    name, seconds, ramp, wall_s = limiting(result, first)
    spacing = signup_spacing()
    lines.append(f'sign-up pacing: {spacing:.0f} s between sign-ups from one egress address (30/min sign-in limit, ~2 requests '
                 f'each); every pool host is its own address, so {grouped["accounts"]} sign-ups only delay a cell start by '
                 f'(sign-ups of its platform / hosts of its pool) x {spacing:.0f} s.')
    lines.append(f'LIMIT: the pool with the largest bound is {name} ({seconds / 60:.0f} min); the plan runs {wall_s / 60:.0f} min '
                 f'with the last cell starting at {ramp / 60:.0f}; longest cell {grouped["longest"] / 60:.0f} min; '
                 f'peak held: ' + ', '.join(f'{pool} {count:g}' for pool, count in sorted(grouped['runs'][first]['peak'].items())))
    lines.append('pools: ' + ', '.join(f'{pool} {count:g}' for pool, count in sorted(sizes.items()))
                 + f'; a browser runner counts as 1/{browser_slots()} of a host per cell.')
    lines.append('seconds per cell: measured steps (e2e/fixtures/steps.json; a row never measured: a tenth of its last golden cell, '
                 f'else of its timeout) + setup (sign-up, installs one by one, team) + cleanup {CLEANUP // 60} min.')
    lines.append('leases (no warm pool): ' + '; '.join(f'{key} hosts serve {life / 60:.0f} min once up, a (re)started one is '
                                                    f'up {delay / 60:.0f} min later, a host below {take / 60:.0f} min left takes '
                                                    'no cell and is ended once free'
                                                    for key, (life, delay, take) in sorted(leases().items()))
                 + f'; a cell starts only on a host that outlives it by {LEASE_MARGIN // 60} min.')
    return '\n'.join(lines)
