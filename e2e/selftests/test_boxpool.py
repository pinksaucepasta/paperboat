"""Boxes (tools/device-smoke/boxpool.sh): rows that need a real machine never get one, and the last box freed reaps its host."""
import os
import subprocess
import unittest
from unittest import mock

from e2e.core import platforms as P, plan
from e2e.fixtures import pool

BOARD = 'az-box-b2-1 up FREE\naz-box-b2-2 up FREE\naz-other up FREE\nlinuxpool-3 up FREE\n'
HOSTS = {name: pool.StaticHost(name, name, P.LINUX) for name in ('az-box-b2-1', 'az-box-b2-2', 'az-other')}


class BoxPoolTest(unittest.TestCase):
    def offered(self, real):
        env = {'E2E_REAL_HOSTS': '1'} if real else {}
        with mock.patch.dict(os.environ, env, clear=False), mock.patch.object(pool, 'static_hosts', return_value=HOSTS), \
                mock.patch.object(pool.guard, 'require_golden'):
            if not real:
                os.environ.pop('E2E_REAL_HOSTS', None)
            return pool.static_candidates(P.LINUX_POOL, BOARD, {})[0]

    def test_a_cell_with_a_real_row_is_never_offered_a_box(self):
        self.assertEqual(self.offered(False), ['az-box-b2-1', 'az-box-b2-2', 'az-other'])
        self.assertEqual(self.offered(True), ['az-other'])

    def test_real_env_follows_plan_rows_real(self):
        self.assertEqual(plan.real_env(['G-47', 'G-10']), {'E2E_REAL_HOSTS': '1'})
        self.assertEqual(plan.real_env(['G-32']), {'E2E_REAL_HOSTS': '1'})
        self.assertEqual(plan.real_env(['G-10', 'G-14']), {})

    def test_freeing_a_box_reaps_and_freeing_a_host_does_not(self):
        calls = []
        done = subprocess.CompletedProcess([], 0, '', '')
        with mock.patch.object(pool, 'run_tool', return_value=done), \
                mock.patch.object(pool.subprocess, 'run', side_effect=lambda argv, **kw: calls.append(argv) or done):
            for name in ('az-box-b2-1', 'linuxpool-3'):
                claim = pool.Claim.__new__(pool.Claim)
                claim.name, claim.purpose, claim.log = name, 'x', lambda text: None
                claim._stop = mock.Mock()
                with mock.patch.object(pool.Claim, 'mine', return_value=True):
                    claim.release()
        self.assertEqual([c[-1] for c in calls], ['reap'])


if __name__ == '__main__':
    unittest.main()
