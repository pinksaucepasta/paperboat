"""The plan table covers every golden row, and its rules hold. No devices."""
import dataclasses
import unittest
from unittest import mock

from e2e.core import meta, plan


class Table(unittest.TestCase):
    def test_every_row_in_meta_ids_is_classified(self):
        self.assertEqual(plan.unclassified(), [], 'classify these rows in e2e/core/plan.py (SHARED, LAST or OWN, and why)')

    def test_an_unclassified_row_is_found_and_refused(self):
        with mock.patch.object(meta, 'IDS', meta.IDS + ('G-99',)):
            self.assertEqual(plan.unclassified(), ['G-99'])
        with self.assertRaises(KeyError) as raised:
            plan.kind('G-99')
        said = raised.exception.args[0]
        self.assertIn("'G-99': shared('<group>'", said, 'the line to add, ready to paste')
        self.assertIn('last(', said)
        self.assertIn('own(', said)
        self.assertIn('presence', said, 'the existing groups, so the integrator picks one')
        self.assertIn('e2e/core/plan.py', said)

    def test_every_entry_is_a_known_row_with_a_reason_and_a_kind(self):
        self.assertEqual(sorted(set(plan.ROWS) - set(meta.IDS)), [], 'a table entry for a row that does not exist')
        for test_id, row in plan.ROWS.items():
            self.assertIn(row.kind, plan.KINDS, test_id)
            self.assertGreater(len(row.why), 10, f'{test_id}: say why')
            self.assertEqual(bool(row.order), row.kind == plan.LAST, f'{test_id}: only LAST rows carry an order')
            self.assertEqual(bool(row.group), row.kind != plan.OWN, f'{test_id}: SHARED and LAST rows name a group, OWN rows have none')

    def test_the_destructive_rows_are_last_or_own_never_shared(self):
        for test_id in ('G-02', 'G-05', 'G-06', 'G-07', 'G-09', 'G-13', 'G-21', 'G-23', 'G-24', 'G-25', 'G-26', 'G-32',
                        'G-33', 'G-34', 'G-35'):
            self.assertNotEqual(plan.kind(test_id), plan.SHARED, test_id)

    def test_g24_runs_after_g20_in_the_same_cell_and_g09_and_g13_are_last_of_theirs(self):
        groups, _ = plan.group_cells(meta.collect(), None, ['web'], 1)
        web = {g.name: g.ids for g in groups}
        self.assertLess(web['web-account'].index('G-20'), web['web-account'].index('G-24'))
        for name in ('presence', 'pair'):
            groups, _ = plan.group_cells(meta.collect(), None, ['linux'], 1)
            ids = next(g.ids for g in groups if g.name == name)
            self.assertEqual(ids[-1], {'presence': 'G-09', 'pair': 'G-13'}[name])


class Containers(unittest.TestCase):
    def test_a_row_is_box_eligible_only_with_a_reason_and_never_a_service_manager_row(self):
        self.assertGreaterEqual(len([1 for row in plan.ROWS.values() if row.box]), 20)
        for test_id, row in plan.ROWS.items():
            if row.box:
                self.assertGreater(len(row.box), 10, test_id)
        for test_id in ('G-04', 'G-09', 'G-13', 'G-22', 'G-25', 'G-26', 'G-27', 'G-32', 'G-33', 'G-35', 'G-37', 'G-39', 'G-45',
                        'G-46', 'G-47', 'G-48', 'G-51'):
            # installer, pb service stop, sshd restarts, systemd units, updater, uninstall, network cuts, docker on the machine, reboot
            self.assertEqual(plan.ROWS[test_id].box, '', test_id)

    def test_containers_split_the_eligible_rows_off_into_a_box_cell_on_linux_and_web_only(self):
        tests = meta.collect()
        plain, _ = plan.group_cells(tests, None, ['linux', 'macos'], 1)
        boxed, _ = plan.group_cells(tests, None, ['linux', 'macos'], 1, containers=True)
        names = {(g.name, g.platform): g.ids for g in boxed}
        self.assertEqual(names[('presence-box', 'linux')], ['G-10', 'G-11'])
        self.assertEqual(names[('presence', 'linux')], ['G-37', 'G-09'], 'docker on the client host runs in a box')
        real = dataclasses.replace(plan.ROWS['G-37'], real='a measured reason')
        with mock.patch.dict(plan.ROWS, {'G-37': real}):
            split = {(g.name, g.platform): g.ids for g in plan.group_cells(tests, None, ['linux'], 1, containers=True)[0]}
        self.assertEqual(split[('presence', 'linux')], ['G-09'])
        self.assertEqual(split[('presence-real', 'linux')], ['G-37'], 'a real host only for the row that says why')
        self.assertEqual(names[('publish', 'linux')], ['G-22'], 'a systemd unit stays where systemd is')
        self.assertNotIn(('presence-box', 'macos'), names, 'a Mac row tests the Mac, not a container')
        self.assertEqual(sorted(i for g in plain for i in g.ids if g.platform == 'linux'),
                         sorted(i for g in boxed for i in g.ids if g.platform == 'linux'), 'no row is lost or doubled')
        self.assertTrue(all(g.box == g.name.endswith('-box') for g in boxed))


class Order(unittest.TestCase):
    def test_shared_rows_come_first_then_last_rows_by_their_order(self):
        self.assertEqual(plan.order_rows(['G-26', 'G-12', 'G-14', 'G-09', 'G-10']),
                         ['G-10', 'G-12', 'G-14', 'G-09', 'G-26'])

    def test_a_shared_row_after_a_last_row_is_refused(self):
        with self.assertRaisesRegex(ValueError, 'G-14 is SHARED but follows G-13'):
            plan.check_order(['G-10', 'G-13', 'G-14'])
        self.assertEqual(plan.check_order(['G-10', 'G-13', 'G-26']), ['G-10', 'G-13', 'G-26'])

    def test_a_cell_asked_to_run_an_own_row_is_refused(self):
        with self.assertRaises(ValueError):
            plan.check_order(['G-10', 'G-39'])

    def test_an_own_row_never_belongs_to_a_group_cell(self):
        with self.assertRaisesRegex(ValueError, 'G-04 is OWN'):
            plan.order_rows(['G-10', 'G-04'])


class Placement(unittest.TestCase):
    """User rule 2026-12-17: a Linux machine is an unprivileged container, else a privileged one, else a real host, and a
    real host only for a row that says in one line why it cannot run in any container (Row.real)."""

    def test_no_row_is_placed_heavier_than_it_needs_and_a_real_host_has_its_reason(self):
        # G-09 was on a real host only because G-37 shared its presence group
        with mock.patch.dict('os.environ', {'E2E_PACK': ''}):
            groups, own = plan.group_cells(meta.collect(), copies=1, containers=plan.packs(), limit=plan.LIMIT)
            for ids, platform in [(g.ids, g.platform) for g in groups] + [([t.id], p) for t, p, _ in own]:
                got = plan.placement(ids, platform)
                for test_id in ids if got != 'runner' else ():
                    row = plan.ROWS[test_id]
                    with self.subTest(row=test_id, platform=platform):
                        self.assertEqual(got, 'real' if row.real.strip() else 'plain' if row.box else 'systemd')

    def test_the_plan_prints_cells_per_placement_and_each_real_hosts_reason(self):
        with mock.patch.dict('os.environ', {'E2E_PACK': ''}):
            groups, own = plan.group_cells(meta.collect(), copies=1, containers=True, limit=plan.LIMIT)
            text = plan.render(groups, own)
            counts = plan.placement_counts(groups, own)
        self.assertEqual(sum(counts.values()), len(groups) + len(own))
        self.assertIn(f'  unprivileged container: {counts["plain"]}', text)
        self.assertIn(f'  real host: {counts["real"]}', text)
        self.assertIn(f'    real host: G-47: {plan.ROWS["G-47"].real}', text)


if __name__ == '__main__':
    unittest.main()
