"""Which golden rows can share a cell's fixture (grouped mode), and the plan of cells that follows from it.

THE table below is the only place a row is classified: row writers never touch it, the E2E lead adds new rows here at
integration (`selftests/test_plan.py` fails for any id in meta.IDS that is missing).

    SHARED  does not harm the cell's account, its paired machines, its team or its browser runner: runs in the group
            cell, on whatever the rows before it left. It never claims a fresh machine of its own (t.device).
    LAST    destructive to the shared fixture (stops or rotates a machine, signs the account out, changes its plan,
            uninstalls, creates a team of its own). Runs in the group cell after every SHARED row, in `order`
            (smaller first: the rows the runner can repair come before the ones that end the fixture).
    OWN     needs hosts nobody else may use: a fresh machine (installer, pairing, login), a stock image, a network
            cut, hosts placed by region, a pristine account. Runs in a cell of its own, as it does today.

A group cell is one platform and one copy. It signs up one throwaway account, claims every host the union of its rows
needs once, shares one browser runner per account, pairs a machine to the account when the first row asks for one, and
creates a team when the first row needs it. (core/group.py is the runner; `python3 -m e2e plan` prints the result.)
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


def shared(why):
    return Row(SHARED, why)


def last(order, why):
    return Row(LAST, why, order)


def own(why):
    return Row(OWN, why)


ROWS = {
    'G-01': shared('signs a second account up in a visitor browser of its own and deletes it after; no machine'),
    'G-02': last(95, 'signs out: the server session the cell account\'s API copy shares ends, later API calls are 401'),
    'G-03': own('pb login on a fresh unpaired machine with two accounts, wrong-account approval'),
    'G-04': own('Linux installer + pb setup on a fresh machine'),
    'G-05': own('macOS installer + pb setup + keychain on a fresh Mac'),
    'G-06': own('Windows installer + pb setup on a fresh host'),
    'G-07': own('stock containers without systemd: restarts the container, kills the daemon, foreign-owned inbox'),
    'G-08': own('pairs two fresh machines with one-shot tokens'),
    'G-09': last(10, 'stops the observed machine cleanly and leaves it stopped (Linux, macOS)'),
    'G-10': shared('console terminal on a paired machine; sessions it opens are its own'),
    'G-11': shared('pb new/detach/attach on a paired machine; the session it leaves is its own'),
    'G-12': last(20, 'takes the target offline for the offline-error step and never starts it again'),
    'G-13': last(30, 'rotates the target\'s sshd host keys and restarts its daemon; later rows must trust it anew'),
    'G-14': shared('scp/sftp/rsync between two paired machines; removes the files it made'),
    'G-15': shared('send/approve over the shared team and machines; shares and inbox policy only on its receiver'),
    'G-16': shared('pb preview on a paired machine; Ctrl+C stops it, list agrees'),
    'G-17': shared('tunnel create and delete on a paired machine'),
    'G-18': shared('preview and tunnel torn down in the row; a signed-out visitor and the owner in browsers'),
    'G-19': shared('reads console pages of the cell account; a machine is removed only under its sabotage switch'),
    'G-20': shared('reads /billing and /usage of a Free account; must run before G-24 changes the plan'),
    'G-21': own('signs a fresh machine in with an api token and revokes the token'),
    'G-22': shared('config sync init/apply on a paired machine against a repo of its own'),
    'G-23': last(40, 'buys a team of its own (Stripe), invites a new member, shares the machine with the team'),
    'G-24': last(50, 'Free to Pro: the account stays on Pro, every Free-plan assertion after it would break'),
    'G-25': own('installs the previous published release on a fresh machine, updates it, rolls back broken ones'),
    'G-26': last(90, 'pb uninstall of the paired machine, then reinstall and re-pair it under a new record'),
    'G-27': own('fresh machine: install, stop the daemon, repair, bugreport upload'),
    'G-28': shared('marketing pages in a signed-out browser; no account, no machine'),
    'G-29': shared('reads /network of the cell account; adds nothing'),
    'G-30': own('asserts the account\'s activity feed from empty in order, which no other row may have touched'),
    'G-31': shared('records and replays a session on a paired machine; the vault it makes stays on the account'),
    'G-32': own('network cuts, relay and edge failover on hosts placed in EU and US'),
    'G-33': own('the published one-liner on a Mac/Windows host no pb was ever installed on'),
    'G-34': own('recipe machines pulling a private GitHub config; two fresh machines, no cell account'),
    'G-35': own('recipe env vault on a fresh target machine that ends uninstalled'),
}


def classified(test_id):
    """The Row of an id; KeyError, with what to do, for an id nobody classified."""
    try:
        return ROWS[test_id]
    except KeyError:
        raise KeyError(f'{test_id} is not classified in e2e/core/plan.py: say SHARED, LAST or OWN and why') from None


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



GROUPED = P.HOSTS + (P.WEB,)  # the platforms a group cell exists for; a container row is always a cell of its own


@dataclasses.dataclass(frozen=True)
class Group:
    """One grouped cell: the rows (Test objects, in the order they run) of one platform and copy."""
    platform: str
    copy: int
    tests: tuple

    @property
    def ids(self):
        return [test.id for test in self.tests]


def group_cells(tests, ids=None, platforms=None, copies=3):
    """([Group], [(Test, platform, copy)]): the group cells and the cells of their own (OWN rows, container rows) of the
    selection. The same selection rules as runner.plan: an unknown id or an empty selection is an error."""
    unknown = sorted(set(ids or ()) - set(tests))
    if unknown:
        raise ValueError(f'no such test: {", ".join(unknown)}')
    chosen = [tests[test_id] for test_id in sorted(ids or tests)]
    groups, own = [], []
    for platform in sorted({platform for test in chosen for platform in test.platforms}):
        if platforms and platform not in platforms:
            continue
        here = [test for test in chosen if platform in test.platforms]
        shared_ids = order_rows(test.id for test in here if kind(test.id) != OWN) if platform in GROUPED else []
        by_id = {test.id: test for test in here}
        for copy in range(1, copies + 1):
            if shared_ids:
                groups.append(Group(platform, copy, tuple(by_id[i] for i in shared_ids)))
            own += [(test, platform, copy) for test in here if test.id not in shared_ids]
    if not groups and not own:
        raise ValueError('the selection has no cells')
    return groups, own


# ---- what a plan costs ---------------------------------------------------------------------------------------------
SETUP_ACCOUNT = 150   # seconds one sign-up takes (assumed: the share of a row's measured time that grouped mode saves)
SETUP_MACHINE = 180   # seconds one install + pair + Online takes (assumed)
GOLDEN_RUNS = ('mac', 'windows', 'linux', 'containers', 'held25', 'rr-web', 'rr-mac')  # run dirs of the last golden


def last_golden_roots():
    root = Path(os.environ.get('E2E_RUNS', Path.home() / 'e2e-runs')) / 'confirm'
    return [root / name for name in GOLDEN_RUNS]


def measured(roots=None, data=None):
    """{(id, platform): (seconds, where from)} from the results.json of the last golden's run dirs: the median of the
    PASS cells, else of the FAIL ones (a SETUP-FAIL says nothing about the row); then durations.json's p95; the row's
    own timeout (half of it) is the caller's last resort."""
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
    """(seconds one cell of this row took, where the number comes from)."""
    if (test.id, platform) in table:
        return table[(test.id, platform)]
    from e2e.fixtures import durations
    p95 = durations.measured_p95(data, test.id, platform) if data else None
    return (float(p95), 'durations.json p95') if p95 else (test.timeout / 2, 'half the timeout (never run)')


def row_setup(test, platform):
    """The seconds of a row's measured time that sign-up and installs account for (assumed constants above)."""
    accounts = 1 if any(need == 'browser' or need.startswith('account') for need in test.needs) else 0
    machines = sum(int(need.partition(':')[2]) for need in test.needs if need.startswith('devices:'))
    return accounts * SETUP_ACCOUNT + machines * SETUP_MACHINE


def hosts_of(test, platform):
    """{pool: hosts} a cell of the row holds all the time: Linux (devices, the browser runner), and the Mac or Windows
    host when the row claims one (the platform's machine is one of the devices)."""
    from e2e.fixtures import hostbudget
    pools = {'linux': hostbudget.linux_need(test, platform)}
    if platform in (P.MACOS, P.WINDOWS) and any(need.startswith('devices:') for need in test.needs):
        pools[platform] = 1
    return {name: count for name, count in pools.items() if count}


def accounts_of(test):
    """Sign-ups a cell of the row makes, from its needs (`account`, `account:2`, `accounts:2`; a team adds the member)."""
    counts = [int(n.partition(':')[2] or 1) for n in test.needs if n.startswith('account')]
    most = max(counts, default=0)
    return max(most, 2) if 'team' in test.needs else most


def own_cost(test, platform, table, data):
    seconds, source = seconds_of(test, platform, table, data)
    return {'seconds': seconds, 'hosts': hosts_of(test, platform), 'source': source,
            'accounts': accounts_of(test),
            'installs': sum(int(n.partition(':')[2]) for n in test.needs if n.startswith('devices:'))}


def group_cost(group, table, data):
    """What one group cell costs: its fixture once, then every row's measured time without its own setup."""
    from e2e.core import group as G
    wanted = G.setups(group.tests, group.platform)
    machines = sum(wanted['devices'].values())
    seconds = int(wanted['account']) * SETUP_ACCOUNT + machines * SETUP_MACHINE
    sources = set()
    for test in group.tests:
        row, source = seconds_of(test, group.platform, table, data)
        sources.add(source)
        seconds += max(row - row_setup(test, group.platform), 30)
    linux = machines - (1 if group.platform in (P.MACOS, P.WINDOWS) and machines else 0) + int(wanted['account'])
    hosts = {'linux': linux}
    if group.platform in (P.MACOS, P.WINDOWS) and machines:
        hosts[group.platform] = 1
    return {'seconds': seconds, 'hosts': {k: v for k, v in hosts.items() if v}, 'source': ', '.join(sorted(sources)),
            'accounts': max((accounts_of(t) for t in group.tests), default=0),
            'installs': machines}


def wall(seconds_list, jobs):
    """Wall time of running the cells `jobs` at a time, the longest first (what runner.run does)."""
    slots = [0.0] * max(1, jobs)
    for seconds in sorted(seconds_list, reverse=True):
        slots[slots.index(min(slots))] += seconds
    return max(slots)


def estimate(groups, own, jobs=8, roots=None, data=None):
    """The plan's cost, grouped against today's mode for the same selection: one cell per row, platform and copy."""
    if data is None:
        try:
            from e2e.fixtures import durations
            data = durations.load()
        except (OSError, ValueError):
            data = None
    table = measured(roots)
    grouped_cells = [group_cost(group, table, data) for group in groups] + [own_cost(t, p, table, data) for t, p, _ in own]
    todays = list(own)
    for group in groups:
        todays += [(test, group.platform, group.copy) for test in group.tests]
    today_cells = [own_cost(t, p, table, data) for t, p, _ in todays]

    def total(cells):
        pools = {}
        for cell in cells:
            for name, count in cell['hosts'].items():
                pools[name] = pools.get(name, 0) + count * cell['seconds']
        return {'cells': len(cells), 'accounts': sum(c['accounts'] for c in cells), 'installs': sum(c['installs'] for c in cells),
                'host_seconds': pools, 'wall': wall([c['seconds'] for c in cells], jobs),
                'claims': {name: sum(c['hosts'].get(name, 0) for c in cells) for name in sorted({n for c in cells for n in c['hosts']})}}
    return {'grouped': total(grouped_cells), 'today': total(today_cells), 'cells': grouped_cells}


def render(groups, own, jobs=8, roots=None):
    """The text `python3 -m e2e plan` prints."""
    from e2e.core import group as G
    result = estimate(groups, own, jobs, roots)
    lines = ['GROUPED CELLS (one account, one set of paired machines, one team, one browser runner per cell)']
    for group, cost in zip(groups, result['cells']):
        wanted = G.setups(group.tests, group.platform)
        shared_ids = [t.id for t in group.tests if kind(t.id) == SHARED]
        last_ids = [t.id for t in group.tests if kind(t.id) == LAST]
        lines.append(f'  {group.platform} #{group.copy}: {len(group.tests)} rows ~{cost["seconds"] / 60:.0f} min; hosts '
                     + ', '.join(f'{name} {count}' for name, count in cost['hosts'].items())
                     + f'; machines {wanted["devices"] or "none"}; account {"yes" if wanted["account"] else "no"}')
        lines.append(f'      shared: {" ".join(shared_ids) or "-"}')
        lines.append(f'      last:   {" ".join(last_ids) or "-"}')
    lines.append('CELLS OF THEIR OWN (as today)')
    for (test, platform, copy), cost in zip(own, result['cells'][len(groups):]):
        hosts = ', '.join(f'{name} {count}' for name, count in cost['hosts'].items()) or 'no host'
        lines.append(f'  {test.id} {platform} #{copy}: ~{cost["seconds"] / 60:.0f} min ({cost["source"]}); hosts {hosts}')
    lines += ['', f'{"":18}{"today (a cell per row)":>24}{"grouped":>14}']
    today, grouped = result['today'], result['grouped']
    for label, key in (('cells', 'cells'), ('sign-ups (accounts)', 'accounts'), ('installs + pairings', 'installs')):
        lines.append(f'{label:18}{today[key]:>24}{grouped[key]:>14}')
    for name in sorted(set(today['claims']) | set(grouped['claims'])):
        lines.append(f'{"host claims " + name:18}{today["claims"].get(name, 0):>24}{grouped["claims"].get(name, 0):>14}')
    for name in sorted(set(today['host_seconds']) | set(grouped['host_seconds'])):
        lines.append(f'{"host-hours " + name:18}{today["host_seconds"].get(name, 0) / 3600:>24.1f}'
                     f'{grouped["host_seconds"].get(name, 0) / 3600:>14.1f}')
    lines.append(f'{"est. wall, " + str(jobs) + " jobs":18}{today["wall"] / 3600:>23.1f}h{grouped["wall"] / 3600:>13.1f}h')
    lines.append(f'seconds per cell: the last golden\'s median per row ({", ".join(GOLDEN_RUNS)} run dirs), else '
                 f'durations.json p95, else half the row timeout; grouped = fixture once ({SETUP_ACCOUNT}s sign-up, '
                 f'{SETUP_MACHINE}s per machine, assumed) + each row without its own setup.')
    return '\n'.join(lines)
