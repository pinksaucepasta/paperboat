"""G-40 (exec): registered, with its long command inside the cell timeout."""
import unittest

from e2e.core import meta, platforms as P
from e2e.suites.golden import g40_exec


class Row(unittest.TestCase):
    def test_registered_with_every_host_platform_and_a_sabotage_switch(self):
        test = meta.load('G-40')
        self.assertIn('G-40', meta.IDS)
        self.assertEqual(tuple(test.platforms), P.HOSTS)
        self.assertEqual(test.needs, ('account', 'devices:2'))
        self.assertIn('daemon-stopped', test.breaks)

    def test_the_long_command_runs_over_thirty_minutes_inside_the_cell_timeout(self):
        self.assertGreater(g40_exec.LONG_SECONDS, 30 * 60)
        self.assertGreater(meta.load('G-40').timeout, g40_exec.LONG_SECONDS + 600 + 600)


if __name__ == '__main__':
    unittest.main()
