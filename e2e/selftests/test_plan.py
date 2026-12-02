"""The plan table covers every golden row, and its rules hold. No devices."""
import unittest
from unittest import mock

from e2e.core import meta, plan


class Table(unittest.TestCase):
    def test_every_row_in_meta_ids_is_classified(self):
        self.assertEqual(plan.unclassified(), [], 'classify these rows in e2e/core/plan.py (SHARED, LAST or OWN, and why)')

    def test_an_unclassified_row_is_found_and_refused(self):
        with mock.patch.object(meta, 'IDS', meta.IDS + ('G-99',)):
            self.assertEqual(plan.unclassified(), ['G-99'])
        with self.assertRaisesRegex(KeyError, 'G-99 is not classified'):
            plan.kind('G-99')

    def test_every_entry_is_a_known_row_with_a_reason_and_a_kind(self):
        self.assertEqual(sorted(set(plan.ROWS) - set(meta.IDS)), [], 'a table entry for a row that does not exist')
        for test_id, row in plan.ROWS.items():
            self.assertIn(row.kind, plan.KINDS, test_id)
            self.assertGreater(len(row.why), 10, f'{test_id}: say why')
            self.assertEqual(bool(row.order), row.kind == plan.LAST, f'{test_id}: only LAST rows carry an order')


class Order(unittest.TestCase):
    def test_shared_rows_come_first_then_last_rows_by_their_order(self):
        self.assertEqual(plan.order_rows(['G-26', 'G-12', 'G-14', 'G-09', 'G-10']),
                         ['G-10', 'G-14', 'G-09', 'G-12', 'G-26'])

    def test_a_shared_row_after_a_last_row_is_refused(self):
        with self.assertRaisesRegex(ValueError, 'G-14 is SHARED but follows G-12'):
            plan.check_order(['G-10', 'G-12', 'G-14'])
        self.assertEqual(plan.check_order(['G-10', 'G-12', 'G-26']), ['G-10', 'G-12', 'G-26'])

    def test_an_own_row_never_belongs_to_a_group_cell(self):
        with self.assertRaisesRegex(ValueError, 'G-04 is OWN'):
            plan.order_rows(['G-10', 'G-04'])


if __name__ == '__main__':
    unittest.main()
