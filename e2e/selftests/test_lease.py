"""How much lease a cell asks for, how that is measured, and when a lost runner turns FAIL into SETUP-FAIL. No ssh,
no runners."""
import json
from pathlib import Path
import tempfile
import time
import types
import unittest
from unittest import mock

from e2e.core import meta, platforms as P, verdict as V
from e2e.core.context import T
from e2e.fixtures import devices, durations, pool
from e2e.tools import measure_durations as measure

DATA = {'cells': {'G-25/linux': {'p95': 1000}}, 'tests': {'G-25': {'p95': 1100}, 'G-14': {'p95': 5000}}}


def row(test_id, timeout):
    return types.SimpleNamespace(needs=(), id=test_id, timeout=timeout)


class Need(unittest.TestCase):
    def test_the_cap_limits_every_ask_and_is_off_without_it(self):
        with mock.patch.dict('os.environ', {'E2E_LEASE_CAP': '3000'}):
            self.assertEqual(durations.lease_need(row('G-25', 2400), 'linux', DATA), 3000)  # 3600 uncapped
            self.assertEqual(durations.lease_need(row('G-14', 600), 'linux', DATA), 2100)  # under the cap: unchanged
            grouped = types.SimpleNamespace(needs=(), id='g', timeout=9000, lease_term=7000)
            self.assertEqual(durations.lease_need(grouped, 'linux', DATA), 3000)
        with mock.patch.dict('os.environ', {}, clear=False) as env:
            env.pop('E2E_LEASE_CAP', None)
            self.assertEqual(durations.lease_need(row('G-25', 2400), 'linux', DATA), 3600)

    def test_setup_plus_one_and_a_half_p95_plus_margin(self):
        self.assertEqual(durations.lease_need(row('G-25', 2400), 'linux', DATA), 900 + 2100 + 600)  # 600 added since

    def test_a_platform_without_data_takes_the_test_across_platforms(self):
        self.assertEqual(durations.lease_need(row('G-25', 2400), 'windows', DATA), 900 + 2250 + 600)

    def test_the_timeout_caps_the_term_and_replaces_it_without_data(self):
        self.assertEqual(durations.lease_need(row('G-14', 1800), 'linux', DATA), 900 + 1800 + 600)
        self.assertEqual(durations.lease_need(row('G-07', 2000), 'debian', DATA), 900 + 2000 + 600)

    def test_the_committed_data_covers_what_was_measured(self):
        data = durations.load()
        for key, found in data['cells'].items():
            test_id, platform = key.split('/')
            self.assertGreater(found['n'], 0, key)
            self.assertLessEqual(found['min'], found['p95'], key)
            self.assertGreaterEqual(data['tests'][test_id]['p95'], 1, key)
            test = meta.load(test_id)
            self.assertGreaterEqual(durations.lease_need(test, platform, data), min(found['p95'], test.timeout) + 600,
                                    key)
        test = meta.load('G-25')
        self.assertLess(durations.lease_need(test, 'windows', data), 900 + test.timeout + 600)


class Claiming(unittest.TestCase):
    """devices.acquire asks the pool, and the runner itself, for the measured need; the browser runner goes the same
    way."""

    def acquire(self, left, role='browser', promised=None):
        asked, watched = [], []
        host = mock.Mock(**{'probe.return_value': True})
        device = mock.Mock(host=host, label='x', os='linux')
        claim = mock.Mock()
        claim.name = 'linuxpool-3'

        def claim_prepared(name, need, purpose, prepare, **_):
            asked.append(need)
            return claim, prepare('linuxpool-3')

        # no reservation left: the claim itself is what asks here (test_hostbudget.py has the reservation)
        t = mock.Mock(platform='windows', copy=1, tag='abc', devices=[], last_host=None, linux_hosts=[],
                      test=row('G-25', 2400))
        t.watch_runner.side_effect = watched.append
        with mock.patch.object(pool, 'claim_prepared', claim_prepared), \
                mock.patch.object(pool, 'golden_host', return_value=host), \
                mock.patch.object(pool, 'require_lease', side_effect=lambda h, n, need, log: asked.append(need) or left), \
                mock.patch.object(devices.guard, 'require_wipeable'), \
                mock.patch.object(devices, 'ensure_clean'), \
                mock.patch.object(devices, 'make', return_value=device), \
                mock.patch.object(durations, 'load', return_value=DATA), \
                mock.patch.dict(devices.PROMISED, promised or {}, clear=True), \
                mock.patch.dict('os.environ', {'E2E_BUILD': ''}):
            devices.acquire(t, role, P.LINUX)
        return asked, watched

    def test_the_pool_and_the_lease_check_get_the_cells_need_and_the_runner_is_watched(self):
        before = time.time()
        asked, watched = self.acquire(4000)
        self.assertEqual(asked, [3750, 3750])  # the cell's platform (windows: across platforms), not the runner's
        self.assertEqual(watched[0].name, 'linuxpool-3')
        self.assertTrue(before + 4000 <= watched[0].lease_end <= time.time() + 4000)

    def test_a_host_checked_when_reserved_owes_only_the_rest_of_that_need(self):
        # golden GROUP-pair windows #3 2026-12-17: reserved at 1952 s for 1800 s, refused 286 s later at 1666 s
        asked, _ = self.acquire(1666, promised={('abc', 'linuxpool-3'): time.time() + 1514})
        self.assertEqual(asked[0], 3750)  # the pool is still asked for the cell's need
        self.assertTrue(1500 <= asked[1] <= 1514, asked)

    def test_a_static_host_has_no_lease_end(self):
        _, watched = self.acquire(None)
        self.assertIsNone(watched[0].lease_end)


class Measure(unittest.TestCase):
    TRANSCRIPT = '\n'.join([
        '23:50:00Z setup: which console is served',
        '23:50:10Z setup: claim a linux runner for the browser',
        '23:56:50Z claimed linuxpool-1 as browser-linuxpool-1',       # 400 s: 280 of it waiting
        '23:57:00Z setup: claim a fresh linux device for peer',
        '23:57:09Z rejected runner linuxpool-2: dirty',
        '23:57:20Z claimed linuxpool-3 as peer-linuxpool-3',          # 20 s: counted in full
        '  stdout: 01:02:03Z claimed nothing as output',
        '23:59:00Z setup: claim a fresh windows device for the machine',
        '00:09:00Z claimed winpool-1 as the machine-winpool-1',       # over midnight, 600 s: 480 waiting
    ])
    STARTED = 20000 * 86400 + 23 * 3600 + 50 * 60

    def test_a_cell_counts_from_its_first_claim_without_the_excess_waiting(self):
        self.assertEqual(measure.claims(self.TRANSCRIPT, self.STARTED), [(10, 410), (420, 440), (540, 1140)])
        self.assertEqual(measure.held_seconds(self.TRANSCRIPT, self.STARTED, 2000.4), 2001 - 10 - 280 - 480)
        self.assertIsNone(measure.held_seconds('23:50:00Z step: x', self.STARTED, 100))

    def test_only_pass_cells_of_runs_that_count(self):
        with tempfile.TemporaryDirectory() as root:
            def cell(run, test_id, copy, total, verdict=V.PASS, sabotage=''):
                path = Path(root) / run / test_id / 'linux' / str(copy)
                path.mkdir(parents=True)
                (path / 'result.json').write_text(json.dumps(
                    {'verdict': verdict, 'sabotage': sabotage, 'seconds': total, 'started': self.STARTED}))
                (path / 'transcript.log').write_text('23:50:00Z setup: claim a fresh linux device for a\n'
                                                     '23:50:05Z claimed linuxpool-1 as a-linuxpool-1\n')
            cell('c-linux', 'G-12', 1, 300)
            cell('c-linux', 'G-12', 2, 500)
            cell('c-linux', 'G-12', 3, 9000, verdict=V.FAIL)
            cell('c-linux', 'G-12', 4, 9000, verdict=V.SETUP_FAIL)
            cell('p-linux', 'G-12', 1, 9000, sabotage='x')
            for run in ('b-linux', 'd-app', 'g07-build', 'g07-published', 'aborted-b-linux', 'g25-windows',
                        'g25b-windows'):
                cell(run, 'G-12', 1, 9000)
            cell('a-linux', 'G-11', 1, 9000)
            cell('a-linux', 'G-04', 1, 70)
            cell('g11b-linux', 'G-11', 1, 80)
            cell('g25-linux', 'G-25', 1, 90)
            kept, unmeasured = measure.samples(root)
            data = measure.table(kept, 'fake')
        self.assertEqual(unmeasured, [])
        self.assertEqual({key: found['p95'] for key, found in data['cells'].items()},
                         {'G-04/linux': 70, 'G-11/linux': 80, 'G-12/linux': 500, 'G-25/linux': 90})
        self.assertEqual(data['tests']['G-12'], {'p95': 500, 'n': 2, 'min': 300})

    def test_p95_is_nearest_rank(self):
        self.assertEqual(measure.p95([3]), 3)
        self.assertEqual(measure.p95(list(range(1, 101))), 95)


BOARD = '''linuxpool-1 up held 59m golden mine
linuxpool-2 down held 40m golden mine
linuxpool-3 down DEAD (job ended, lock void) was: golden mine
'''


class Watch(unittest.TestCase):
    def setUp(self):
        for patcher in (mock.patch.object(pool.time, 'sleep'), mock.patch.object(pool, 'board', return_value=BOARD)):
            patcher.start()
            self.addCleanup(patcher.stop)

    def watch(self, name, lease_end=None, answers=lambda: False):
        return pool.RunnerWatch(name, lease_end, answers)

    def test_silent_and_down_or_dead_is_gone(self):
        self.assertIn('board shows it down', self.watch('linuxpool-2').gone(100))
        self.assertIn('board shows it DEAD', self.watch('linuxpool-3').gone(100))

    def test_silent_and_past_its_lease_is_gone(self):
        self.assertIn('lease ended 40s before', self.watch('linuxpool-1', lease_end=60).gone(100))

    def test_silence_alone_is_no_proof(self):
        self.assertIsNone(self.watch('linuxpool-1', lease_end=101).gone(100))
        self.assertIsNone(self.watch('linuxpool-1').gone(100))  # a static host has no lease end
        self.assertIsNone(self.watch('linuxpool-9').gone(100))  # not on the board at all
        with mock.patch.object(pool, 'board', side_effect=V.SetupError('runner board failed')):
            self.assertIsNone(self.watch('linuxpool-2').gone(100))

    def test_a_runner_that_answers_is_alive_whatever_the_board_or_its_lease_say(self):
        watch = self.watch('linuxpool-2', lease_end=1, answers=mock.Mock(side_effect=[True, False, False]))
        self.assertIsNone(watch.gone(100))
        self.assertIsNone(watch.gone(100))  # and it stays alive for this verdict, even if it dies afterwards

    def test_one_missed_answer_is_not_silence(self):
        self.assertIsNone(self.watch('linuxpool-2', answers=mock.Mock(side_effect=[False, True])).gone(100))

    def test_a_probe_that_raises_is_silence(self):
        shutting_down = mock.Mock(side_effect=V.SetupError('is shutting down'))
        self.assertIn('down', self.watch('linuxpool-2', answers=shutting_down).gone(100))


class Verdict(unittest.TestCase):
    def execute(self, body, *watches):
        test = meta.golden('G-12', title='t', platforms=(P.LINUX,), asserts=['a'], timeout=60,
                           breaks={'x': 'break x'})(body).golden
        directory = Path(tempfile.mkdtemp())
        t = T(test, P.LINUX, 'run', 1, directory)
        for watch in watches:
            t.watch_runner(watch)
        evidence = []
        with mock.patch.object(T, 'evidence', lambda self: evidence.append(1)):
            record = t.execute()
        written = json.loads((directory / 'result.json').read_text())
        self.assertEqual((written['verdict'], written['reason']), (record['verdict'], record['reason']))
        return record, evidence

    @staticmethod
    def broken_peer(t):
        with t.step('exec'):
            t.check(False, 'peer stopped answering')

    @staticmethod
    def dead_peer(t):  # not an assertion: the harness could not talk to the peer
        with t.step('exec'):
            raise RuntimeError('ssh: connection timed out')

    @staticmethod
    def watch(*answers):
        return mock.Mock(**{'gone.side_effect': list(answers)})

    def test_a_failed_assertion_stays_fail_when_a_runner_is_lost_later(self):
        # a non-independent step: its CheckFailed is not in failed_steps, yet it is a real assertion (G-47 on 12-08)
        for body in (self.broken_peer, lambda t: t.wait_until(lambda: False, 0, 'the peer answers')):
            record, evidence = self.execute(body, self.watch('linuxpool-2 does not answer over ssh'))
            self.assertEqual((record['verdict'], record['failed_steps']), (V.FAIL, []))
            self.assertIn('linuxpool-2', record['runner_gone'])
            self.assertNotIn('runner gone:', record['reason'])
            self.assertEqual(evidence, [1])

    def test_a_failure_with_a_lost_runner_is_setup_fail_and_keeps_the_error(self):
        record, evidence = self.execute(self.dead_peer, self.watch(None, None),
                                        self.watch('linuxpool-2 does not answer over ssh and the board shows it down'))
        self.assertEqual(record['verdict'], V.SETUP_FAIL)
        self.assertRegex(record['reason'], r'^runner gone: linuxpool-2 .*RuntimeError: ssh: connection timed out')
        self.assertIn('linuxpool-2', record['runner_gone'])
        self.assertEqual((record['step'], evidence), ('exec', [1]))

    def test_recorded_step_failures_stay_fail_when_a_runner_is_lost(self):
        def body(t):
            with t.step('first', independent=True):
                t.check(False, 'one')
        record, _ = self.execute(body, self.watch('gone'))
        self.assertEqual((record['verdict'], len(record['failed_steps'])), (V.FAIL, 1))
        self.assertIn('one', record['reason'])
        self.assertIn('gone', record['runner_gone'])

    def test_a_failure_with_every_runner_alive_stays_fail(self):
        watch = self.watch(None, None)
        record, _ = self.execute(self.broken_peer, watch)
        self.assertEqual(record['verdict'], V.FAIL)
        self.assertNotIn('runner_gone', record)
        self.assertEqual(watch.gone.call_count, 2)  # at the verdict, and after evidence for a lagging board

    def test_a_board_that_lagged_is_asked_again_after_the_evidence(self):
        record, _ = self.execute(self.dead_peer, self.watch(None, 'it is gone'))
        self.assertEqual(record['verdict'], V.SETUP_FAIL)

    def test_a_check_that_breaks_changes_nothing_and_a_pass_is_not_checked(self):
        record, _ = self.execute(self.broken_peer, self.watch(RuntimeError('x'), RuntimeError('x')))
        self.assertEqual(record['verdict'], V.FAIL)
        watch = self.watch()
        record, _ = self.execute(lambda t: None, watch)
        self.assertEqual((record['verdict'], watch.gone.call_count), (V.PASS, 0))


if __name__ == '__main__':
    unittest.main()
