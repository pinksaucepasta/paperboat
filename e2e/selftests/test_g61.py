"""G-61 (offline teammate stored send): registration only; the row is qualified by its live run."""
import unittest

from e2e.core import meta, platforms as P, plan
from e2e.suites.golden import g61_offline_stored_send as g61


class MetaAndPlan(unittest.TestCase):
    def test_row_is_registered_and_classified(self):
        test = meta.load('G-61')
        self.assertEqual(test.id, 'G-61')
        self.assertEqual(tuple(test.platforms), (P.LINUX,))
        self.assertEqual(test.needs, ('account:2', 'team', 'devices:2'))
        self.assertEqual(plan.kind('G-61'), plan.OWN)
        self.assertEqual(plan.placement(['G-61'], P.LINUX), 'systemd', 'its firewall rules run in a privileged box (measured 2026-12-17)')
        self.assertIn('bucket-unreachable', test.breaks)


if __name__ == '__main__':
    unittest.main()
