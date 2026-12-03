"""The Linux pool is one name (E2E_LINUX_POOL): circlepool hosts are golden runners, claimed, leased and budgeted like linuxpool's."""
import os
import subprocess
import sys
import unittest

from e2e.platforms import guard

CODE = """
from e2e.core import platforms as P
from e2e.fixtures import hostbudget, pool, warm
print(P.LINUX_POOL, pool.POOLS[P.DEBIAN], pool.STATIC_PLATFORMS, hostbudget.LINUX, warm.POOLS['linux'])
"""


def run(pool_name):
    env = dict(os.environ, **({'E2E_LINUX_POOL': pool_name} if pool_name else {}))
    return subprocess.run([sys.executable, '-c', CODE], env=env, capture_output=True, text=True, check=False)


class LinuxPool(unittest.TestCase):
    def test_default_is_linuxpool_everywhere(self):
        done = run('')
        self.assertEqual(done.stdout.split()[:2], ['linuxpool', 'linuxpool'], done.stderr)
        self.assertEqual(done.stdout.split()[-2:], ['linuxpool', 'linuxpool'])

    def test_circlepool_replaces_it_everywhere(self):
        done = run('circlepool')
        self.assertEqual(done.stdout.split()[:2], ['circlepool', 'circlepool'], done.stderr)
        self.assertEqual(done.stdout.split()[-2:], ['circlepool', 'circlepool'])
        self.assertIn("'circlepool': 'linux'", done.stdout)

    def test_another_name_is_refused(self):
        self.assertNotEqual(run('bluepool').returncode, 0)

    def test_guard_accepts_circlepool_runners_only_under_their_own_name(self):
        guard.require_golden('circlepool-3', 'circlepool-3')
        with self.assertRaises(Exception):
            guard.require_golden('circlepool-3', 'somewhere-else')


if __name__ == '__main__':
    unittest.main()
