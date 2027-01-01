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
    reboot: str = ''  # why the row needs a machine that comes back after a reboot (`reboot` in the machine list)
    once: str = ''    # why the row runs in one cell per run, whatever --copies (it disturbs shared infrastructure)


def shared(group, why):
    return Row(SHARED, why, 0, group)


def last(group, order, why):
    return Row(LAST, why, order, group)


def own(why, reboot='', once=''):
    return Row(OWN, why, 0, '', reboot, once)


ROWS = {
    'G-01': shared('web-pages', 'signs a second account up in a visitor browser of its own and deletes it after; no machine'),
    'G-02': last('web-account', 95, 'signs out: the server session the cell account\'s API copy shares ends, later API calls are 401'),
    'G-03': own('pb login on a fresh unpaired machine with two accounts, wrong-account approval'),
    'G-04': own('Linux installer + pb setup on a fresh machine; uninstalled at its cleanup'),
    'G-05': own('macOS installer + pb setup + keychain on a fresh Mac; uninstalled at its cleanup'),
    'G-06': own('Windows installer + pb setup on a fresh host; uninstalled at its cleanup'),
    'G-07': own('stock containers without systemd: restarts the container, kill -9 of the daemon, foreign-owned inbox'),
    'G-08': own('pairs fresh machines with one-shot tokens and asserts the account lists exactly one machine'),
    'G-09': last('presence', 10, 'stops the observed machine (pb daemon stop, Windows OS stop); it is started again at the row\'s end'),
    'G-10': shared('presence', 'console terminal on a paired machine; sessions it opens are its own'),
    'G-11': shared('presence', 'pb new/detach/attach on a paired machine; the session it leaves is its own'),
    'G-12': shared('pair', 'takes the target offline for the offline-error step; brings it back at the row\'s end'),
    'G-13': last('pair', 30, 'rotates the target\'s sshd host keys and restarts its daemon; later rows must trust it anew'),
    'G-14': shared('publish', 'scp/sftp/rsync between two paired machines; removes the files it made'),
    'G-15': shared('team', 'send/approve over the shared team and machines; shares and inbox policy only on its receiver'),
    'G-16': shared('publish', 'pb tunnel <port> on a paired machine; Ctrl+C stops it, list agrees'),
    'G-17': shared('publish', 'tunnel create and delete on a paired machine'),
    'G-18': shared('publish', 'temporary and lasting tunnel torn down in the row; a signed-out visitor and the owner in browsers'),
    'G-19': shared('web-pages', 'reads console pages of the cell account; a machine is removed only under its sabotage switch'),
    'G-20': shared('web-account', 'reads /billing and /usage of a Free account; runs before G-24 changes the plan'),
    'G-21': own('signs a fresh machine in with an api token and revokes the token'),
    'G-22': shared('publish', 'config sync init/apply on a paired machine against a repo of its own'),
    'G-23': last('team', 40, 'buys a team of its own (pb team create, Stripe), invites a new member, shares the machine with the team'),
    'G-24': last('web-account', 50, 'Free to Pro: the account stays on Pro, every Free-plan assertion after it would break'),
    'G-25': own('installs the previous published release on a fresh machine, updates it, rolls back broken ones'),
    'G-26': last('uninstall', 90, 'pb uninstall of the paired machine, then reinstall and re-pair it under a new record'),
    'G-27': own('fresh machine: install, stop the daemon, repair, bugreport upload'),
    'G-28': shared('web-pages', 'marketing pages in a signed-out browser; no account, no machine'),
    'G-29': shared('web-account', 'reads /network of the cell account; adds nothing'),
    'G-30': own('asserts the account\'s activity feed from empty in order, which no other row may have touched'),
    'G-31': shared('web-pages', 'records and replays a session on a paired machine; the vault it makes stays on the account'),
    'G-32': own('network cuts, relay and edge failover on hosts placed in EU and US'),
    'G-33': own('the published one-liner on a Mac/Windows host no pb was ever installed on; uninstalled at its end'),
    'G-34': own('recipe machines pulling a private GitHub config; two fresh machines, revoked at its end, no cell account'),
    'G-35': own('recipe env vault on a fresh target machine that ends uninstalled'),
    'G-36': last('team', 35, 'buys the cell team (shared with G-15) and member, shares the machine into it, sets a deny rule and tokens; the smoke restores the policy, the token holder ends signed out, the share is removed'),
    'G-37': last('presence', 5, 'buys its own team for session sharing, revokes and pauses machines and services of its own throwaway containers, starts docker containers on the client host'),
    'G-39': own('buys its own teams, signs a second account in, enrolls containers and changes the smoke\'s SSO team (Require SSO, under a cross-copy lock): its README says OWN; its macOS cell runs only the keep-awake leg (one paired Mac, pmset checked), the rest is Linux-only'),
    'G-40': shared('pair', 'exec --timeout, Ctrl-C, a 30-minute command, pb ping and pb wait on the paired machines; its remote processes end with the row'),
    'G-42': own('signs a throwaway account up and deletes it; the shared account is only read'),
    'G-44': shared('pair', 'generates and sources completion scripts, reads machine names; installs only a missing bash-completion package'),
    'G-45': own('cuts the network of its two machines (the client for a 5 minute blip and a refused-relay window, the target for UDP): its README says OWN'),
    'G-46': own('cuts the API addresses on its own hosts and drives its own paired containers'),
    'G-47': own('restarts the daemon and reboots its own claimed hosts (sudo -n systemctl reboot / shutdown -r now, Windows reboot); sleep/wake is a recorded SKIP; a rebooted host is no fixture for another row',
                 reboot='needs a machine marked `reboot` in the machine list'),
    'G-48': own('plan limits on a throwaway account of its own: refuses oversized transfers and bursts that block sign-in from the host network for about a minute; free_plan.py refuses an account that bought seats'),
    'G-51': own('buys, cancels and removes seats on throwaway accounts of its own with fixture containers on the Linux host'),
    'G-52': last('pair', 25, 'logout, pb switch, an interrupted pb setup and pb reset then pb pair: signs the shared machine out and re-pairs it (proven enrolled in cleanup), so G-13 stays the last of the cell'),
    'G-54': shared('pair', 'reads the CLI against the reference pages and runs refusals; the offline machine step restores the target in cleanup'),
    'G-58': own('restarts the edge container the browser terminal goes through on the real stack; needs account, a paired machine and a browser like G-10',
                once='restarts a live edge: one restart per E2E run, not one per copy'),
    'G-59': own('runs mitmproxy, OS proxy and firewall drop rig on a fresh host with a Linux outside peer'),
    'G-57': own('buys its own paid team (Stripe sandbox) for the team bucket, then cancels the plan at once: the plan loss ends the account fixture, split from G-31 so G-31 stays under 30 minutes'),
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


def cell_env(ids):
    """What the runner tells a cell about its machines. E2E_REBOOT_HOSTS=1: a row of the cell reboots its machines, so it
    claims the `reboot` ones first (fixtures/claims.py)."""
    return {'E2E_REBOOT_HOSTS': '1'} if any(ROWS.get(i, Row('', '')).reboot for i in ids) else {}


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


GROUPED = P.HOSTS + (P.WEB,)  # the platforms a group cell exists for; a stock-image container row is a cell of its own


@dataclasses.dataclass(frozen=True)
class Group:
    """One grouped cell: the rows (Test objects, in the order they run) of one named group, platform and copy."""
    name: str
    platform: str
    copy: int
    tests: tuple

    @property
    def ids(self):
        return [test.id for test in self.tests]


def cut(rows, platform, limit):
    """[rows] of a group: whole, or split into cells of at most `limit` seconds. Parts after the first are named by the
    number: `name-2`, ..."""
    if not rows:
        return []
    return [rows] if not limit else pack(rows, platform, limit)


def group_cells(tests, ids=None, platforms=None, copies=3, limit=None):
    """([Group], [(Test, platform, copy)]): the group cells (one per group name, platform and copy) and the cells of
    their own (OWN rows, container rows) of the selection. The same selection rules as runner.plan: an unknown id or an
    empty selection is an error. `limit`: seconds; a group whose cell would take longer is split into `<name>`,
    `<name>-2`, ... (pack()), each with its own sign-up and machines."""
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
        parts = []  # (name, rows)
        for name in sorted(named):
            parts += [(name if n == 1 else f'{name}-{n}', rows) for n, rows in enumerate(cut(named[name], platform, limit), 1)]
        for copy in range(1, copies + 1):
            for name, rows in parts:
                cells.append(Group(name, platform, copy, tuple(by_id[i] for i in order_rows(t.id for t in rows))))
            grouped = {test.id for rows in named.values() for test in rows}
            own += [(test, platform, copy) for test in here if test.id not in grouped and copy <= copies_of(test.id, copies)]
    if not cells and not own:
        raise ValueError('the selection has no cells')
    return cells, own


# ---- what a plan costs ---------------------------------------------------------------------------------------------
# From the step times (e2e/fixtures/steps.json, `python3 -m e2e.tools.measure_steps`): a cell is its sign-up, installs
# and pairings, its rows' steps and about two minutes of cleanup. Waiting for a machine is not counted.
STEPS = Path(__file__).resolve().parents[1] / 'fixtures' / 'steps.json'
CLEANUP = 120         # seconds per cell
BROWSER_PREP = 60     # the browser runner's Playwright, once per cell that has an account
TEAM_SETUP = 300      # a paid team through Stripe's test Checkout, once per cell whose rows need one
FALLBACK_STEPS = 0.10 # a row never measured: a tenth of its timeout
LIMIT = 30 * 60       # no cell longer than this: a group is split into cells that each fit
WARN = 25 * 60


@functools.lru_cache(maxsize=1)
def step_times():
    return json.loads(STEPS.read_text())


def row_steps(test, platform):
    """(seconds the row's own steps take, where the number comes from)."""
    rows = step_times()['rows']
    if f'{test.id}/{platform}' in rows:
        return rows[f'{test.id}/{platform}']['steps'], 'measured steps'
    other = [found['steps'] for key, found in rows.items() if key.split('/')[0] == test.id]
    if other:
        return statistics.median(other), 'measured steps of another platform'
    return test.timeout * FALLBACK_STEPS, 'a tenth of its timeout (never run)'


def fixture_seconds(wanted, team=False):
    """The setup a cell pays once: sign-up and browser, then each machine's install and login one after the other, and
    the team. `wanted`: group.setups()."""
    data = step_times()
    seconds = (data['signup'] + BROWSER_PREP) if wanted['account'] else 0
    for platform, count in wanted['devices'].items():
        seconds += count * (data['install'].get(platform, 90) + data['login'])
    return seconds + (TEAM_SETUP if team else 0)


def cell_parts(tests, platform):
    """(fixture, steps, cleanup) seconds of one cell of these rows on this platform."""
    from e2e.core import group as G
    wanted = G.setups(tests, platform)
    steps = sum(row_steps(test, platform)[0] for test in tests)
    return fixture_seconds(wanted, any('team' in test.needs for test in tests)), steps, CLEANUP


def pack(tests, platform, limit=LIMIT):
    """The rows of one group split into cells that each take `limit` seconds or less, sharing nothing but the group's
    name: first fit by decreasing steps. A row that does not fit alone is a cell of its own."""
    bins = []
    for test in sorted(tests, key=lambda t: (-row_steps(t, platform)[0], t.id)):
        for rows in bins:
            if sum(cell_parts(rows + [test], platform)) <= limit:
                rows.append(test)
                break
        else:
            bins.append([test])
    return sorted(([t for i in order_rows(t.id for t in rows) for t in rows if t.id == i] for rows in bins),
                  key=lambda rows: rows[0].id)


def accounts_of(test):
    """Sign-ups a cell of the row makes, from its needs (`account`, `account:2`, `accounts:2`; a team adds the member)."""
    counts = [int(n.partition(':')[2] or 1) for n in test.needs if n.startswith('account')]
    most = max(counts, default=0)
    return max(most, 2) if 'team' in test.needs else most


def installs_of(test):
    return sum(int(n.partition(':')[2]) for n in test.needs if n.startswith('devices:'))


def job_pool(platform):
    """The queue a platform's cells wait in (containers share one)."""
    return 'containers' if platform in P.CONTAINERS else platform


def machines_of(tests, platform):
    """{linux|macos|windows: machines} a cell of these rows holds at once."""
    from e2e.core import group as G
    from e2e.fixtures import claims
    union = tests[0] if len(tests) == 1 else G.group_test(tests, platform)
    found = {P.LINUX: claims.linux_need(union, platform) + sum(claims.placed_need(test) for test in tests)}
    if platform in (P.MACOS, P.WINDOWS) and installs_of(union):
        found[platform] = 1
    return {name: count for name, count in found.items() if count}


def own_cost(test, platform):
    fixture, steps, cleanup = cell_parts([test], platform)
    return {'seconds': fixture + steps + cleanup, 'fixture': fixture, 'steps': steps,
            'machines': machines_of([test], platform), 'accounts': accounts_of(test), 'installs': installs_of(test),
            'why': ROWS[test.id].why if test.id in ROWS else ''}


def group_cost(group):
    """What one group cell costs: its fixture once, then every row's steps, then the cleanup."""
    from e2e.core import group as G
    fixture, steps, cleanup = cell_parts(list(group.tests), group.platform)
    return {'seconds': fixture + steps + cleanup, 'fixture': fixture, 'steps': steps,
            'machines': machines_of(list(group.tests), group.platform),
            'accounts': max((accounts_of(t) for t in group.tests), default=0),
            'installs': sum(G.setups(group.tests, group.platform)['devices'].values()), 'why': ''}


def render(groups, own):
    """The text `python3 -m e2e plan` prints."""
    named = [(f'{g.name} {g.platform} #{g.copy}', group_cost(g), g) for g in groups] + \
        [(f'{t.id} {p} #{c}', own_cost(t, p), None) for t, p, c in own]
    lines = [f'CELLS (a group cell: one sign-up, its rows\' machines paired once, one team if a row needs it; at most '
             f'{LIMIT // 60} min)']
    for label, cost, group in named:
        machines = ', '.join(f'{name} {count}' for name, count in cost['machines'].items()) or 'none'
        lines.append(f'  {label}: {cost["seconds"] / 60:.0f} min (setup {cost["fixture"] / 60:.1f} + steps '
                     f'{cost["steps"] / 60:.1f} + cleanup {CLEANUP / 60:.0f}); machines {machines}')
        if group:
            lines.append(f'      rows: {" ".join(i for i in group.ids if kind(i) == SHARED) or "-"}   then LAST: '
                         f'{" ".join(i for i in group.ids if kind(i) == LAST) or "-"}')
    near = sorted(((label, cost['seconds']) for label, cost, _ in named if cost['seconds'] > WARN), key=lambda i: -i[1])
    lines += ['', f'CELLS OVER {WARN // 60} MIN' + ('' if near else ': none')]
    lines += [f'  {label}: {seconds / 60:.0f} min' for label, seconds in near]
    most = {}
    for _, cost, _ in named:
        for name, count in cost['machines'].items():
            most[name] = max(most.get(name, 0), count)
    lines += ['', f'{len(named)} cells, {sum(c["accounts"] for _, c, _ in named)} sign-ups, '
                  f'{sum(c["installs"] for _, c, _ in named)} installs, '
                  f'{sum(c["seconds"] for _, c, _ in named) / 3600:.1f} cell-hours',
              'machines the biggest cell needs at once (a list with fewer makes that cell SETUP-FAIL): '
              + (', '.join(f'{name} {count}' for name, count in sorted(most.items())) or 'none')]
    return '\n'.join(lines)
