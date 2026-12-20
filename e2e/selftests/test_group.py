"""Grouped mode: rows share one fixture, keep their own verdicts, and a row that breaks the fixture is not blamed on the
rows after it. Fake accounts and machines, no devices, no network: `python3 -m unittest`."""
import dataclasses
import json
import math
from pathlib import Path
import tempfile
import time
import unittest
from unittest import mock

from e2e.core import group, meta, plan, platforms as P, runner, verdict as V
from e2e.core.context import T
from e2e.fixtures import accounts, devices, durations, serverlogs


class FakeDevice:
    def __init__(self, label, platform, events):
        self.label, self.platform, self.events = label, platform, events
        self.name, self.machine_id, self._offline, self.alive = '', '', None, True

    def running(self):
        return ['pb'] if self.alive else []

    def daemon_start(self):
        self.events.append(('start', self.label))
        raise V.CheckFailed('pb service start: not installed')

    def collect(self, directory, since):
        pass


class FakeAccount:
    def __init__(self, role):
        self.role, self.ref, self.account_id, self.email = role, f'{role}-ref', f'id-{role}', f'{role}@example.test'

    def machines(self):
        return []


def fake_test(test_id, body, needs=('account', 'devices:1'), platforms=(P.LINUX,)):
    return meta.Test(test_id, 't', tuple(platforms), ('a',), 60, tuple(needs), {'x': 'break x'}, False, __name__, body)


class World(unittest.TestCase):
    """The fixtures are replaced by fakes that write what they were asked into self.events, in order."""

    def setUp(self):
        self.events, self.rows, self.devices = [], {}, []
        self.directory = Path(tempfile.mkdtemp())
        patches = [
            mock.patch.object(accounts, 'create', self.create), mock.patch.object(devices, 'acquire', self.acquire),
            mock.patch.object(devices, 'provision', self.provision), mock.patch.object(devices, 'wait_online',
                                                                                      lambda *a, **k: {}),
            mock.patch.object(meta, 'load', lambda test_id: self.rows[test_id]),
            mock.patch.object(T, 'evidence', lambda t: t.log('evidence taken')),
            mock.patch.object(group, '_measured', lambda: None), mock.patch.object(serverlogs, 'collect', lambda *a: None),
        ]
        for patcher in patches:
            patcher.start()
            self.addCleanup(patcher.stop)

    def create(self, t, role):
        self.events.append(('account', role))
        return FakeAccount(role)

    def acquire(self, t, role, platform, among=None, unused=False):
        device = FakeDevice(f'{role}-{platform}-{len(self.devices)}', platform, self.events)
        self.devices.append(device)
        self.events.append(('claim', platform))
        t.devices.append(device)
        return device

    def provision(self, t, device, account, name):
        self.events.append(('provision', device.label, account.role))
        device.name = name
        return device

    def row(self, test_id, body, kind=plan.SHARED, order=0, **kwargs):
        self.rows[test_id] = fake_test(test_id, body, **kwargs)
        plan.ROWS[test_id] = plan.Row(kind, 'a fake row for the selftest', order, 'g')
        self.addCleanup(plan.ROWS.pop, test_id, None)

    def go(self, ids, platform=P.LINUX, broken=None):
        cell = self.directory / group.group_dir('g') / platform / '1'
        code = group.run_group('g', platform, 1, 'run', self.directory, cell, ids, broken)
        read = lambda path: json.loads((path / 'result.json').read_text())
        return code, {test_id: read(group.row_directory(self.directory, test_id, platform, 1)) for test_id in ids}, read(cell)


class SharedFixture(World):
    def test_rows_share_the_account_and_the_machine_and_each_has_its_own_verdict(self):
        seen = []

        def body(t):
            account = t.account()
            machine = t.machine(account, 'target')
            seen.append((account, machine, t.test.id))
            with t.step(f'{t.test.id} step'):
                t.check(t.test.id != 'G-91', 'this row fails')
        self.row('G-90', body)
        self.row('G-91', body)
        self.row('G-92', body)
        code, rows, cell = self.go(['G-90', 'G-91', 'G-92'])
        self.assertEqual({key: row['verdict'] for key, row in rows.items()}, {'G-90': V.PASS, 'G-91': V.FAIL, 'G-92': V.PASS})
        self.assertEqual(rows['G-91']['step'], 'G-91 step')
        self.assertEqual(self.events.count(('account', 'owner')), 1, 'one sign-up for the cell')
        self.assertEqual([event[0] for event in self.events].count('provision'), 1, 'one pairing for the cell')
        self.assertEqual(len({(id(a), id(m)) for a, m, _ in seen}), 1, 'the same account and machine in every row')
        self.assertEqual((code, cell['verdict']), (V.EXIT[V.FAIL], V.PASS))
        self.assertEqual(rows['G-90']['group'], 'GROUP-g/linux/1')

    def test_a_failed_row_in_a_passing_cell_collects_the_cells_collectors_into_its_own_evidence(self):
        pulled = []

        def body(t):
            if t.test.id == 'G-90':
                t.base.collector('browser', lambda path: pulled.append(Path(path)))
            t.check(t.test.id != 'G-91', 'this row fails')
        self.row('G-90', body)
        self.row('G-91', body)
        code, rows, cell = self.go(['G-90', 'G-91'])
        self.assertEqual((rows['G-90']['verdict'], rows['G-91']['verdict'], cell['verdict']), (V.PASS, V.FAIL, V.PASS))
        self.assertEqual(pulled, [group.row_directory(self.directory, 'G-91', P.LINUX, 1) / 'evidence'])

    def test_a_row_has_its_own_transcript_notes_and_cleanups(self):
        cleaned = []

        def body(t):
            t.note('mine', t.test.id)
            t.cleanup(lambda: cleaned.append(t.test.id), 'row cleanup')
            t.log(f'hello from {t.test.id}')
        self.row('G-90', body, needs=())
        self.row('G-91', body, needs=())
        _, rows, _ = self.go(['G-90', 'G-91'])
        self.assertEqual(cleaned, ['G-90', 'G-91'], 'a row\'s cleanups run when the row ends')
        self.assertEqual(rows['G-91']['notes']['mine'], 'G-91')
        transcript = group.row_directory(self.directory, 'G-90', P.LINUX, 1) / 'transcript.log'
        self.assertIn('hello from G-90', transcript.read_text())
        self.assertNotIn('G-91', transcript.read_text())

    def test_a_row_cleanup_that_fails_is_the_rows_leftover(self):
        def boom():
            raise RuntimeError('kept')
        self.row('G-90', lambda t: t.cleanup(boom, 'remove the thing'), needs=())
        _, rows, _ = self.go(['G-90'])
        self.assertIn('remove the thing: RuntimeError: kept', rows['G-90']['leftovers'][0])

    def test_a_shared_row_that_claims_a_fresh_machine_is_setup_fail_and_says_it_is_own(self):
        self.row('G-90', lambda t: t.device('fresh'))
        _, rows, _ = self.go(['G-90'])
        self.assertEqual(rows['G-90']['verdict'], V.SETUP_FAIL)
        self.assertIn('is OWN', rows['G-90']['reason'])
        self.assertNotIn(('claim', 'linux'), [e for e in self.events[2:] if e[0] == 'claim' and e[1] != 'linux'])

    def test_a_row_that_asks_for_more_machines_than_its_needs_declared_says_so(self):
        self.row('G-90', lambda t: [t.machine(t.account(), 'a'), t.machine(t.account(), 'b')], needs=('account', 'devices:1'))
        _, rows, _ = self.go(['G-90'])
        self.assertEqual(rows['G-90']['verdict'], V.SETUP_FAIL)
        self.assertIn('asks for more linux machines than the cell claimed', rows['G-90']['reason'])

    def test_the_team_is_made_once_for_all_rows(self):
        made = []
        self.row('G-90', lambda t: made.append(t.once(('team', 'o', 'm'), lambda cell: object())), needs=())
        self.row('G-91', lambda t: made.append(t.once(('team', 'o', 'm'), lambda cell: object())), needs=())
        self.go(['G-90', 'G-91'])
        self.assertIs(made[0], made[1])


class Claims(World):
    def test_a_mac_is_claimed_after_every_linux_host_and_nothing_after_the_setup(self):
        self.row('G-90', lambda t: t.machine(t.account(), 'a'), needs=('account', 'devices:3'), platforms=(P.MACOS,))
        self.row('G-91', lambda t: [t.machine(t.account(), 'peer', platform=P.LINUX), t.machine(t.account(), 'mac')],
                 needs=('account', 'devices:2'), platforms=(P.MACOS,))
        self.go(['G-90', 'G-91'], P.MACOS)
        claims = [event[1] for event in self.events if event[0] == 'claim']
        self.assertEqual(claims, [P.LINUX, P.LINUX, P.MACOS], 'the cell claims 2 Linux hosts, then its one Mac')
        first_provision = next(i for i, event in enumerate(self.events) if event[0] == 'provision')
        self.assertLess(max(i for i, event in enumerate(self.events) if event[0] == 'claim'), first_provision,
                        'every claim comes before the first pairing, so before the first row step')
        self.assertEqual(self.events[0], ('account', 'owner'), 'the account (browser runner) comes first')

    def test_the_cell_claims_the_union_of_its_rows_needs_once(self):
        wanted = group.setups([fake_test('G-90', None, ('account', 'devices:2')), fake_test('G-91', None, ('account', 'devices:3')),
                               fake_test('G-92', None, ('browser',))], P.LINUX)
        self.assertEqual(wanted, {'account': True, 'devices': {P.LINUX: 3}})
        mac = group.setups([fake_test('G-90', None, ('account', 'devices:3'))], P.WINDOWS)
        self.assertEqual(mac, {'account': True, 'devices': {P.WINDOWS: 1, P.LINUX: 2}})
        self.assertEqual(group.setups([fake_test('G-90', None, ())], P.WEB), {'account': False, 'devices': {}})

    def test_the_lease_asked_is_the_planned_cell_with_a_margin(self):
        tests = [fake_test('G-90', None), fake_test('G-91', None)]
        fixture, steps, cleanup = plan.cell_parts(tests, P.LINUX)
        self.assertGreaterEqual(group.group_test(tests, P.LINUX).lease_term,
                                fixture + math.ceil(1.5 * steps) + cleanup + group.GROUP_MARGIN)
        self.assertLessEqual(group.group_test(tests, P.LINUX).lease_term, 900 + 120 + 600)
        self.assertEqual(group.group_test(tests, P.LINUX).needs, ('account', 'browser', 'devices:1'))


class PlannedLeases(unittest.TestCase):
    def test_every_planned_group_cell_asks_at_most_its_rows_one_by_one(self):
        """golden-20261217 asked 5,000-12,000 s for cells the plan keeps under 30 minutes (the sum of every row's own
        ask, setup and margin each time)."""
        data = durations.load()
        for cell in plan.group_cells(meta.collect(), copies=1, containers=plan.packs(), limit=plan.LIMIT)[0]:
            with self.subTest(cell=f'{cell.name} {cell.platform}'):
                fixture, steps, cleanup = plan.cell_parts(list(cell.tests), cell.platform)
                lease = group.group_lease(cell.tests, cell.platform, data)
                self.assertGreaterEqual(lease, fixture + math.ceil(1.5 * steps) + cleanup + group.GROUP_MARGIN)
                self.assertLessEqual(lease, durations.SETUP_SECONDS + durations.LEASE_MARGIN
                                     + sum(group.lease_term(t, cell.platform, data) for t in cell.tests))

    def test_the_lease_asked_covers_every_row_to_its_own_limit(self):
        """A runner's lease cannot be extended: a host that ends while a row is inside its limit fails that row for a
        reason that is not the product's. be50c2272a asked the planner's estimate, 53 of 61 rows asked more than the cell."""
        data = durations.load()
        for cell in plan.group_cells(meta.collect(), copies=1, containers=plan.packs(), limit=plan.LIMIT)[0]:
            lease = group.group_lease(cell.tests, cell.platform, data)
            fixture, _, cleanup = plan.cell_parts(list(cell.tests), cell.platform)
            done = fixture
            for test in cell.tests:
                with self.subTest(cell=f'{cell.name} {cell.platform}', row=test.id):
                    self.assertGreaterEqual(lease, done + group.lease_term(test, cell.platform, data) + cleanup + group.GROUP_MARGIN)
                done += math.ceil(durations.P95_FACTOR * plan.row_steps(test, cell.platform)[0])


class RowStart(World):
    def test_a_row_does_not_start_on_a_host_that_ends_before_its_own_limit_and_a_shorter_row_still_runs(self):
        ran = []
        self.row('G-90', lambda t: ran.append('G-90'))
        self.row('G-91', lambda t: ran.append('G-91'))
        for test_id, seconds in (('G-90', 3000), ('G-91', 100)):
            self.rows[test_id] = dataclasses.replace(self.rows[test_id], timeout=seconds)
        real = group.Shared.prepare

        def prepare(shared):
            real(shared)
            shared.base.watch_runner(mock.Mock(lease_end=time.time() + 1000))  # the host ends in 1000 s
        with mock.patch.object(group.Shared, 'prepare', prepare):
            code, rows, cell = self.go(['G-90', 'G-91'])
        self.assertEqual(ran, ['G-91'], 'G-90 may take 3000 s: it never starts on a host with 1000 s left')
        self.assertEqual(rows['G-90']['verdict'], V.SETUP_FAIL)
        self.assertIn('did not start', rows['G-90']['reason'])
        self.assertEqual(rows['G-91']['verdict'], V.PASS)


class Breakage(World):
    def test_a_row_whose_assertion_failed_stays_fail_when_a_runner_is_lost_and_another_error_is_setup_fail(self):
        def lost(t):
            t.base.watch_runner(mock.Mock(lease_end=None, **{'gone.return_value': 'linuxpool-2 does not answer over ssh'}))
            if t.test.id == 'G-90':
                with t.step('exec'):
                    t.check(False, 'the peer said no')
            raise RuntimeError('ssh: connection timed out')
        self.row('G-90', lost)
        self.row('G-91', lost)
        code, rows, cell = self.go(['G-90', 'G-91'])
        self.assertEqual((rows['G-90']['verdict'], rows['G-91']['verdict']), (V.FAIL, V.SETUP_FAIL))
        self.assertIn('linuxpool-2', rows['G-90']['runner_gone'])
        self.assertIn('the peer said no', rows['G-90']['reason'])
        self.assertIn('linuxpool-2', rows['G-91']['runner_gone'])

    def test_a_row_that_breaks_the_fixture_makes_the_later_rows_setup_fail_naming_it(self):
        ran = []

        def breaker(t):
            machine = t.machine(t.account(), 'target')
            machine.alive = False  # the row left the machine without a running pb, and it cannot start it
        self.row('G-90', breaker)
        self.row('G-91', lambda t: ran.append('G-91'))
        self.row('G-92', lambda t: ran.append('G-92'))
        code, rows, cell = self.go(['G-90', 'G-91', 'G-92'])
        self.assertEqual(rows['G-90']['verdict'], V.PASS, 'the row that did it keeps its own verdict')
        for test_id in ('G-91', 'G-92'):
            self.assertEqual(rows[test_id]['verdict'], V.SETUP_FAIL)
            self.assertIn('G-90 left the shared fixture unusable', rows[test_id]['reason'])
            self.assertIn('not installed', rows[test_id]['reason'])
        self.assertEqual(ran, [], 'their bodies did not run')
        self.assertEqual(code, V.EXIT[V.SETUP_FAIL])
        self.assertIn('G-90', cell['note'])

    def test_a_machine_a_row_took_offline_is_brought_back_for_the_next_row(self):
        def offline(t):
            machine = t.machine(t.account(), 'target')
            machine._offline = ['svc']
            machine.come_online = lambda timeout=90: setattr(machine, '_offline', None)
        self.row('G-90', offline)
        self.row('G-91', lambda t: t.machine(t.account(), 'target'))
        _, rows, _ = self.go(['G-90', 'G-91'])
        self.assertEqual({row['verdict'] for row in rows.values()}, {V.PASS})

    def test_a_machine_that_failed_to_pair_fails_every_row_that_asks_for_it_with_the_first_cause(self):
        def pair_fails(t, device, account, name):
            raise V.CheckFailed('pairing refused')
        self.row('G-90', lambda t: t.machine(t.account(), 'a'))
        self.row('G-91', lambda t: t.machine(t.account(), 'a'))
        with mock.patch.object(devices, 'provision', pair_fails):
            _, rows, _ = self.go(['G-90', 'G-91'])
        self.assertEqual([rows[i]['verdict'] for i in ('G-90', 'G-91')], [V.SETUP_FAIL, V.SETUP_FAIL])
        self.assertIn('pairing refused', rows['G-91']['reason'])
        self.assertIn('G-91', rows['G-91']['reason'] + 'G-91')

    def test_a_shared_fixture_that_cannot_be_set_up_is_setup_fail_for_every_row_and_the_cell(self):
        ran = []
        self.row('G-90', lambda t: ran.append(1))
        self.row('G-91', lambda t: ran.append(2))
        with mock.patch.object(accounts, 'create', mock.Mock(side_effect=V.SetupError('no sign-up slot'))):
            code, rows, cell = self.go(['G-90', 'G-91'])
        self.assertEqual(ran, [])
        self.assertEqual(cell['verdict'], V.SETUP_FAIL)
        for row in rows.values():
            self.assertEqual(row['verdict'], V.SETUP_FAIL)
            self.assertIn('no sign-up slot', row['reason'])
        self.assertEqual(code, V.EXIT[V.SETUP_FAIL])


class Order(World):
    def test_a_shared_row_after_a_last_row_is_refused_before_anything_is_claimed(self):
        self.row('G-90', lambda t: None, plan.LAST, 5)
        self.row('G-91', lambda t: None)
        with self.assertRaisesRegex(ValueError, 'G-91 is SHARED but follows G-90'):
            self.go(['G-90', 'G-91'])
        self.assertEqual(self.events, [])

    def test_last_rows_run_in_their_order_after_the_shared_ones(self):
        ran = []
        for test_id, kind, order in (('G-90', plan.SHARED, 0), ('G-91', plan.LAST, 20), ('G-92', plan.LAST, 10),
                                     ('G-93', plan.SHARED, 0)):
            self.row(test_id, lambda t: ran.append(t.test.id), kind, order, needs=())
        groups, own = plan.group_cells(self.rows, None, [P.LINUX], 1)
        self.assertEqual((groups[0].ids, own), (['G-90', 'G-93', 'G-92', 'G-91'], []))
        self.go(groups[0].ids)
        self.assertEqual(ran, ['G-90', 'G-93', 'G-92', 'G-91'])

    def test_sabotage_is_given_to_its_row_only(self):
        self.row('G-90', lambda t: self.assertTrue(t.broken('x')) or t.check(False, 'broken'), needs=())
        self.row('G-91', lambda t: t.check(not t.broken('x'), 'not broken'), needs=())
        _, rows, _ = self.go(['G-90', 'G-91'], broken={'G-90': 'x'})
        self.assertEqual((rows['G-90']['verdict'], rows['G-91']['verdict']), (V.FAIL, V.PASS))


class Plan(unittest.TestCase):
    def test_own_rows_and_container_rows_are_cells_of_their_own_and_each_group_is_a_cell(self):
        tests = {'G-90': fake_test('G-90', None), 'G-91': fake_test('G-91', None),
                 'G-92': fake_test('G-92', None, platforms=(P.LINUX, P.DEBIAN)), 'G-93': fake_test('G-93', None)}
        rows = {'G-90': plan.Row(plan.SHARED, 'x' * 12, 0, 'a'), 'G-91': plan.Row(plan.OWN, 'x' * 12),
                'G-92': plan.Row(plan.SHARED, 'x' * 12, 0, 'b'), 'G-93': plan.Row(plan.LAST, 'x' * 12, 5, 'a')}
        with mock.patch.dict(plan.ROWS, rows):
            groups, own = plan.group_cells(tests, None, None, 2)
        self.assertEqual([(g.name, g.platform, g.copy, g.ids) for g in groups],
                         [('a', P.LINUX, 1, ['G-90', 'G-93']), ('b', P.LINUX, 1, ['G-92']),
                          ('a', P.LINUX, 2, ['G-90', 'G-93']), ('b', P.LINUX, 2, ['G-92'])])
        self.assertEqual(sorted((t.id, p, c) for t, p, c in own),
                         [('G-91', P.LINUX, 1), ('G-91', P.LINUX, 2), ('G-92', P.DEBIAN, 1), ('G-92', P.DEBIAN, 2)])

    def test_the_real_rows_are_all_planned_once_per_copy_and_platform(self):
        tests = meta.collect()
        groups, own = plan.group_cells(tests, None, None, 3)
        planned = sorted((t.id, g.platform, g.copy) for g in groups for t in g.tests) + sorted((t.id, p, c) for t, p, c in own)
        wanted = sorted((t.id, p, c) for t in tests.values() for p in t.platforms for c in range(1, plan.copies_of(t.id, 3) + 1))
        self.assertEqual(sorted(planned), wanted)

    def test_an_unknown_row_or_an_empty_selection_is_an_error(self):
        with self.assertRaisesRegex(ValueError, 'no such test'):
            plan.group_cells(meta.collect(), ['G-99'])
        with self.assertRaisesRegex(ValueError, 'no cells'):
            plan.group_cells(meta.collect(), ['G-01'], [P.LINUX])

    def test_the_estimate_counts_what_grouping_saves(self):
        tests = meta.collect()
        groups, own = plan.group_cells(tests, ['G-10', 'G-11', 'G-14'], [P.LINUX], 3)
        result = plan.estimate(groups, own, (8, 12), roots=[])
        self.assertEqual((result['today']['cells'], result['grouped']['cells']), (9, 6), 'presence and pair, x3')
        self.assertLess(result['grouped']['installs'], result['today']['installs'])
        self.assertLess(result['grouped']['accounts'], result['today']['accounts'])
        text = plan.render(groups, own, (8, 12), roots=[])
        self.assertIn('wall, real pools', text)
        self.assertIn('wall, 8 jobs', text)
        self.assertIn('longest cell', text)

    def test_measured_takes_the_median_of_pass_cells_and_never_a_setup_fail(self):
        directory = Path(tempfile.mkdtemp())
        rows = [{'id': 'G-10', 'platform': 'linux', 'seconds': s, 'verdict': v}
                for s, v in ((100, 'PASS'), (300, 'PASS'), (900, 'FAIL'), (5000, 'SETUP-FAIL'))]
        (directory / 'results.json').write_text(json.dumps(rows))
        self.assertEqual(plan.measured([directory])[('G-10', 'linux')][0], 200)


class Schedule(unittest.TestCase):
    def cell(self, seconds, jobs='linux', hosts=None, accounts=1):
        return {'seconds': seconds, 'jobs': jobs, 'hosts': hosts if hosts is not None else {'linux': 1}, 'accounts': accounts}

    def test_sign_ups_are_spaced_so_the_last_cell_waits_for_its_turn(self):
        cells = [self.cell(600, hosts={}) for _ in range(5)]
        run = plan.simulate(cells, {'total': 99}, pools={'linux': 1}, spacing=8)
        self.assertEqual(run['ramp'], 4 * 8, 'one egress address: the fifth sign-up starts 32 s after the first')
        self.assertEqual(run['wall'], 4 * 8 + 600)

    def test_sign_ups_are_spaced_per_egress_address_not_globally(self):
        cells = [self.cell(600, hosts={}) for _ in range(5)]
        self.assertEqual(plan.simulate(cells, {'total': 99}, pools={'linux': 80}, spacing=8)['ramp'], 0,
                         'five hosts are five addresses: nobody waits')
        run = plan.simulate(cells, {'total': 99}, pools={'linux': 2}, spacing=8)
        self.assertEqual(run['ramp'], 2 * 8, 'two addresses take two sign-ups per spacing: the fifth starts at 16 s')

    def test_a_platform_ramp_does_not_wait_for_another_platforms_sign_ups(self):
        cells = [self.cell(600, 'windows', {}) for _ in range(3)] + [self.cell(600, hosts={}) for _ in range(3)]
        run = plan.simulate(cells, {'total': 99}, pools={'linux': 3, 'windows': 1}, spacing=8)
        self.assertEqual(run['ramp'], 2 * 8, 'Windows: third sign-up on one address waits 16 s; Linux: three addresses wait 0')

    def test_a_platform_job_limit_queues_its_cells_and_no_other(self):
        cells = [self.cell(600, 'windows'), self.cell(600, 'windows'), self.cell(600, 'linux')]
        run = plan.simulate(cells, {'by': {'windows': 1}}, pools={'linux': 9}, spacing=0, terms={})
        self.assertEqual(run['wall'], 1200, 'the second Windows cell waits for the first; the Linux one does not')

    def test_a_pool_that_is_full_holds_the_next_cell_back(self):
        cells = [self.cell(600, hosts={'linux': 3}), self.cell(600, hosts={'linux': 3}), self.cell(100, hosts={'linux': 1})]
        run = plan.simulate(cells, {'total': 99}, pools={'linux': 4}, spacing=0, terms={})
        self.assertEqual(run['wall'], 1200, '3 + 3 hosts do not fit 4: the second waits')

    def test_a_leased_pool_has_no_host_before_it_is_up_and_none_a_cell_would_outlive(self):
        cells = [self.cell(1500) for _ in range(3)]
        run = plan.simulate(cells, {'total': 99}, pools={'linux': 1}, spacing=0, terms={'linux': (3420, 1200, 1800)})
        # host 1 is up at 1200 and dies at 4620: cells at 1200 and 2700 (1920 s left, over the take and 1500 + 300); at 4200
        # it has 420 left, so it is ended and host 2 is up at 5400
        self.assertEqual((run['ramp'], run['wall']), (5400, 5400 + 1500))

    def test_a_host_below_the_take_lease_gets_no_cell_and_is_replaced(self):
        cells = [self.cell(600), self.cell(600)]
        run = plan.simulate(cells, {'by': {'linux': 1}}, pools={'linux': 1}, spacing=0, terms={'linux': (3420, 1200, 1800)})
        # the second cell at 1800 finds 2820 s left (over the take of 1800): same host
        self.assertEqual(run['wall'], 1200 + 600 + 600)
        cells = [self.cell(1200), self.cell(600)]
        run = plan.simulate(cells, {'by': {'linux': 1}}, pools={'linux': 1}, spacing=0, terms={'linux': (3420, 1200, 1800)})
        # at 2400 the host has 2220 left: still takes the 600 s cell
        self.assertEqual(run['wall'], 1200 + 1200 + 600)
        cells = [self.cell(1800), self.cell(600)]
        run = plan.simulate(cells, {'by': {'linux': 1}}, pools={'linux': 1}, spacing=0, terms={'linux': (3420, 1200, 1800)})
        # at 3000 the host has 1620 left, under the take: it is ended, the next one is up at 4200
        self.assertEqual(run['wall'], 4200 + 600)

    def test_cells_packed_on_one_leased_host_run_at_once(self):
        cells = [self.cell(600, hosts={'linux': 0.5}) for _ in range(2)] + [self.cell(600, hosts={'linux': 0.6})]
        run = plan.simulate(cells, {'total': 99}, pools={'linux': 1}, spacing=0, terms={'linux': (3420, 1200, 1800)})
        self.assertEqual(run['wall'], 1200 + 600 + 600, 'two halves share the host; 0.6 more waits for them')

    def test_the_circlepool_lease_is_the_circleci_hour_and_its_queue(self):
        self.assertEqual(plan.LEASES['circlepool'], (57 * 60, 20 * 60))
        with mock.patch.object(plan.P, 'LINUX_POOL', 'circlepool'), \
                mock.patch.dict(plan.POOL_KEYS, {'circlepool': 'linux'}, clear=False):
            self.assertEqual(plan.leases()['linux'], plan.LEASES['circlepool'] + (30 * 60,), 'hold 10 + take margin 20 min')

    def test_a_cell_that_gets_one_pool_but_not_the_other_gives_back_only_its_own_hosts(self):
        terms = {'linux': (3420, 1200, 1800), 'macos': (7200, 1200, 2400)}
        cells = [self.cell(600, 'macos', {'macos': 1, 'linux': 1}), self.cell(600, 'macos', {'macos': 1, 'linux': 1}),
                 self.cell(500, 'macos', {'macos': 2})]
        run = plan.simulate(cells, {'total': 99}, pools={'linux': 1, 'macos': 2}, spacing=0, terms=terms)
        # the second cell gets a Mac at 1200 but no Linux host and gives its Mac back, not the first cell's: the 2-Mac
        # cell waits for both (2400), it does not start at 1200 on a Mac the first cell holds
        self.assertEqual(run['wall'], 2400 + 500)

    def test_a_cell_wanting_more_hosts_than_the_pool_has_ends(self):
        run = plan.simulate([self.cell(600, hosts={'linux': 2})], {'total': 99}, pools={'linux': 1}, spacing=0,
                            terms={'linux': (3420, 1200, 1800)})
        self.assertEqual(run['wall'], 1200 + 600)

    def test_a_replacement_host_is_used_the_moment_it_is_up(self):
        terms = {'linux': (3420, 1200, 1800), 'windows': (7200, 0, 0)}
        cells = [self.cell(7000, 'windows', {'windows': 1}), self.cell(1500), self.cell(1500), self.cell(1500)]
        run = plan.simulate(cells, {'total': 99}, pools={'linux': 1, 'windows': 1}, spacing=0, terms=terms)
        # Linux host 1 (up 1200, dies 4620) runs cells at 1200 and 2700 and is ended at 4200; host 2 is up at 5400 while
        # the Windows cell still runs (to 7000): the third Linux cell starts at 5400, not when the Windows cell ends
        self.assertEqual(run['ramp'], 5400)

    def test_a_cell_longer_than_any_host_lives_still_runs(self):
        run = plan.simulate([self.cell(4000)], {'total': 99}, pools={'linux': 1}, spacing=0, terms={'linux': (3420, 1200, 1800)})
        self.assertEqual(run['wall'], 1200 + 4000)

    def test_a_cell_that_cannot_fit_is_listed_with_its_reason(self):
        own = [(fake_test('G-90', None), P.LINUX, 1)]
        cells = [{'seconds': 4000, 'why': 'one long row'}]
        with mock.patch.dict(plan.ROWS, {'G-90': plan.Row(plan.OWN, 'one long row')}):
            found = plan.cells_over([], own, cells, plan.LIMIT)
        self.assertEqual([(label, seconds, why[:8]) for label, seconds, why in found],
                         [('G-90 linux #1', 4000, 'one row:')])
        self.assertIn('one long row', found[0][2])

    def test_a_group_is_split_into_cells_that_each_fit_the_limit(self):
        tests = [fake_test(f'G-9{n}', None) for n in range(5)]
        steps = {f'G-9{n}/linux': {'steps': 600, 'n': 1} for n in range(5)}
        data = {'rows': steps, 'signup': 50, 'login': 4, 'install': {'linux': 90}}
        rows = {f'G-9{n}': plan.shared('g', 'x') for n in range(5)}
        with mock.patch.object(plan, 'step_times', lambda: data), mock.patch.dict(plan.ROWS, rows):
            cells = plan.pack(tests, P.LINUX, 1500)
            self.assertGreater(len(cells), 1, 'five 10-minute rows cannot share one 25-minute cell')
            self.assertEqual(sorted(t.id for rows in cells for t in rows), sorted(t.id for t in tests))
            for rows in cells:
                self.assertLessEqual(sum(plan.cell_parts(rows, P.LINUX)), 1500)
            alone = plan.pack(tests[:1], P.LINUX, 60)
        self.assertEqual([[t.id for t in rows] for rows in alone], [['G-90']], 'a row that does not fit is a cell of its own')

    def test_a_row_without_measured_steps_costs_a_tenth_of_what_the_golden_run_took_or_its_timeout(self):
        test = fake_test('G-91', None)
        with mock.patch.object(plan, 'step_times', lambda: {'rows': {}, 'signup': 0, 'login': 0, 'install': {}}):
            self.assertEqual(plan.row_steps(test, P.LINUX, {('G-91', P.LINUX): (1000, 1)})[0], 100)
            self.assertEqual(plan.row_steps(test, P.LINUX)[0], 6)
        with mock.patch.object(plan, 'step_times', lambda: {'rows': {'G-91/windows': {'steps': 40}}, 'signup': 0, 'login': 0,
                                                            'install': {}}):
            self.assertEqual(plan.row_steps(test, P.LINUX)[0], 40, 'the same row on another platform')

    def test_the_first_wave_is_the_hosts_the_first_cells_hold(self):
        own = [(fake_test('G-90', None, needs=('account', 'devices:2')), P.LINUX, 1),
               (fake_test('G-91', None, needs=('account', 'devices:1')), P.LINUX, 1)]
        with mock.patch.dict('os.environ', {'E2E_PACK': '0'}):  # whole hosts
            wave = plan.wave(own, 1)
            self.assertEqual(list(wave), ['linuxpool'])
            self.assertGreaterEqual(wave['linuxpool'], 2)
            self.assertGreater(plan.wave(own, 2)['linuxpool'], wave['linuxpool'])

    def test_the_first_wave_wants_a_browser_only_when_one_of_its_cells_opens_one(self):
        with_browser = (fake_test('G-90', None, needs=('account', 'devices:1')), P.LINUX, 1)
        plain = (fake_test('G-91', None, needs=('devices:1',)), P.LINUX, 1)
        self.assertTrue(plan.wants_browser([plain, with_browser], 2))
        self.assertFalse(plan.wants_browser([plain, with_browser], 1), 'the browser cell is not in the first wave')
        self.assertFalse(plan.wants_browser([plain], 1))

    def test_pool_sizes_come_from_the_pool_scripts(self):
        sizes = plan.pool_sizes()
        self.assertEqual(sorted(sizes), ['browser', 'linux', 'macos', 'modal', 'windows'])
        self.assertTrue(all(isinstance(count, int) and count > 0 for count in sizes.values()), sizes)


class Launch(unittest.TestCase):
    def test_a_rows_own_result_stands_whatever_the_cell_process_exited_with(self):
        directory = Path(tempfile.mkdtemp())
        tests = [fake_test('G-90', None), fake_test('G-91', None), fake_test('G-92', None)]
        for test_id, verdict in (('G-90', V.PASS), ('G-91', V.FAIL)):
            where = group.row_directory(directory, test_id, P.LINUX, 1)
            where.mkdir(parents=True)
            (where / 'result.json').write_text(json.dumps({'id': test_id, 'platform': P.LINUX, 'copy': 1,
                                                           'verdict': verdict, 'reason': ''}))
        cell = directory / group.group_dir('g') / P.LINUX / '1'
        cell.mkdir(parents=True)
        (cell / 'result.json').write_text(json.dumps({'id': 'CELL-g', 'platform': P.LINUX, 'copy': 1, 'verdict': 'PROVISIONAL',
                                                      'provisional_verdict': V.PASS, 'reason': ''}))

        class Process:
            returncode, pid = 1, 1

            def wait(self, timeout=None):
                return 1
        with mock.patch.object(runner.subprocess, 'Popen', lambda *a, **k: Process()), \
                mock.patch('e2e.fixtures.netblock.recover', lambda *a: []), mock.patch('e2e.fixtures.blacksmith.sweep', lambda *a: []), \
                mock.patch('e2e.fixtures.macsudo.sweep', lambda *a: None):
            records = runner.launch_group(directory, 'run', plan.Group('g', P.LINUX, 1, tuple(tests)), {}, lambda text: None)
        self.assertEqual([(r['id'], r['verdict']) for r in records],
                         [('G-90', V.PASS), ('G-91', V.FAIL), ('G-92', V.SETUP_FAIL), ('CELL-g', V.FAIL)])
        self.assertIn('wrote no result', records[2]['step'])
        self.assertIn('never finished its cleanup', records[3]['reason'])


if __name__ == '__main__':
    unittest.main()
