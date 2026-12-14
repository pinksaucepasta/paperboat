"""Account.machines() follows next_cursor through every page of GET /machines, keeps the source filter, and stops
at 50 pages with a failed check instead of looping."""
import unittest
from unittest import mock

from e2e.core import verdict as V
from e2e.fixtures import accounts


class MachinePages(unittest.TestCase):
    def account(self, *answers):
        acct = accounts.Account.__new__(accounts.Account)
        return acct, mock.patch.object(acct, 'data', side_effect=list(answers))

    def test_both_pages_come_back_and_the_cursor_is_sent_encoded(self):
        acct, patch = self.account({'items': [{'id': 'm1'}], 'next_cursor': 'x/y='},
                                   {'items': [{'id': 'm2'}], 'total': 2})
        with patch as data:
            machines = acct.machines(source='recipe')
        self.assertEqual([m['id'] for m in machines], ['m1', 'm2'])
        self.assertEqual([c.args for c in data.call_args_list],
                         [('GET', '/machines?source=recipe'), ('GET', '/machines?source=recipe&cursor=x%2Fy%3D')])

    def test_a_bare_list_and_a_single_page_stay_one_request(self):
        acct, patch = self.account([{'id': 'm1'}])
        with patch as data:
            self.assertEqual(acct.machines(), [{'id': 'm1'}])
        self.assertEqual(data.call_count, 1)

    def test_more_than_the_page_bound_fails_the_check(self):
        acct, patch = self.account(*[{'items': [], 'next_cursor': 'c'}] * 50)
        with patch as data, self.assertRaises(V.CheckFailed):
            acct.machines(max_pages=50)
        self.assertEqual(data.call_count, 50)


if __name__ == '__main__':
    unittest.main()
