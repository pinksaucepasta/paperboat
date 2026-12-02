"""The warm pool of `e2e run --preclaim` (fixtures/warm.py) and the step timings measure_steps reads from transcripts."""
import json
import os
from pathlib import Path
import tempfile
import unittest
from unittest import mock

from e2e.fixtures import pool, warm
from e2e.tools import measure_steps


class Warm(unittest.TestCase):
    def setUp(self):
        self.directory = Path(tempfile.mkdtemp())
        self.locks = self.directory / 'locks'
        for name in ('linuxpool-1', 'linuxpool-2', 'winpool-1'):
            (self.locks / name).mkdir(parents=True)
            (self.locks / name / 'owner').write_text('golden warm run\n')
        patches = [mock.patch.object(pool, 'LOCKS', self.locks), mock.patch.dict(os.environ, {warm.ENV: ''})]
        for patcher in patches:
            patcher.start()
            self.addCleanup(patcher.stop)
        self.path = self.directory / 'warm.json'
        self.path.write_text(json.dumps({'linuxpool-1': 'linuxpool', 'linuxpool-2': 'linuxpool', 'winpool-1': 'winpool'}))
        os.environ[warm.ENV] = str(self.path)

    def test_without_a_warm_pool_nothing_is_adopted(self):
        os.environ[warm.ENV] = ''
        self.assertEqual(warm.available('linuxpool'), [])
        self.assertFalse(warm.adopt('linuxpool-1', 'a cell'))

    def test_a_warm_host_is_adopted_once_and_the_lock_becomes_the_cells(self):
        self.assertEqual(warm.available('linuxpool'), ['linuxpool-1', 'linuxpool-2'])
        self.assertTrue(warm.adopt('linuxpool-1', 'cell A', session='s'))
        self.assertEqual((self.locks / 'linuxpool-1' / 'owner').read_text().strip(), 'cell A')
        self.assertEqual((self.locks / 'linuxpool-1' / 'session').read_text().strip(), 's')
        self.assertFalse(warm.adopt('linuxpool-1', 'cell B'), 'a second cell does not get the same host')
        self.assertEqual(warm.available('linuxpool'), ['linuxpool-2'])
        self.assertEqual(warm.available('winpool'), ['winpool-1'], 'pools are separate')

    def test_try_claim_takes_a_warm_host_without_asking_the_runner_tool(self):
        with mock.patch.object(pool.guard, 'require_golden'), mock.patch.object(pool, 'run_tool') as tool:
            claim = pool.try_claim('linuxpool-2', 'cell A')
            claim._stop.set()
        tool.assert_not_called()
        self.assertTrue(claim.mine())

    def test_candidates_offer_the_warm_hosts_first(self):
        with mock.patch.object(pool, 'offered', lambda names, rejected, log=None: list(names)), \
                mock.patch.object(pool, 'free_candidates', lambda *a: ['linuxpool-9', 'linuxpool-1']):
            self.assertEqual(pool.candidates('linuxpool', 1, {}), ['linuxpool-1', 'linuxpool-2', 'linuxpool-9'])

    def test_release_frees_only_the_hosts_no_cell_adopted(self):
        freed = []
        claims = [mock.Mock(name=n) for n in ('linuxpool-1', 'linuxpool-2')]
        for claim, name in zip(claims, ('linuxpool-1', 'linuxpool-2')):
            claim.name = name
        warm.adopt('linuxpool-1', 'cell A')
        with mock.patch.object(pool, 'free_quietly', lambda claim, log: freed.append(claim.name)):
            warm.release(claims)
        self.assertEqual(freed, ['linuxpool-2'])
        self.assertNotIn(warm.ENV, os.environ)

    def test_a_peak_in_hosts_rounds_up_to_whole_hosts_per_pool(self):
        self.assertEqual(warm.wants({'linux': 27.25, 'macos': 8, 'windows': 0, 'browser': 3}),
                         {'linuxpool': 28, 'macpool': 8})


TRANSCRIPT = """\
10:00:00Z setup: claim a fresh linux device for a
10:00:10Z claimed linuxpool-3
10:00:20Z setup: wait for a sign-in slot
10:01:20Z setup: install, pair and bring online a
10:02:50Z setup: pb login on a
10:02:54Z step: first
10:05:54Z step: second
10:07:54Z pb logs saved before uninstall
10:09:54Z deleting account
"""


class Measure(unittest.TestCase):
    def test_a_transcript_gives_steps_signup_install_and_login(self):
        found = measure_steps.measure_cell(TRANSCRIPT, 'linux')
        self.assertEqual(found['steps'], 300, 'first step to the first cleanup line')
        self.assertEqual(found['signup'], 60, 'the sign-in slot wait up to the next marker')
        self.assertEqual(found['install'], {'linux': [90]})
        self.assertEqual(found['login'], [4])

    def test_a_transcript_that_never_reached_its_steps_has_none(self):
        self.assertNotIn('steps', measure_steps.measure_cell('10:00:00Z setup: wait for a sign-in slot\n', 'linux'))

    def test_the_clock_passing_midnight_does_not_go_backwards(self):
        text = '23:59:50Z step: a\n00:00:10Z pb logs saved before uninstall\n'
        self.assertEqual(measure_steps.measure_cell(text, 'linux')['steps'], 20)


if __name__ == '__main__':
    unittest.main()
