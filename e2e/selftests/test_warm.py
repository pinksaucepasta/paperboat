"""The warm pool of `e2e run --preclaim` (fixtures/warm.py) and the step timings measure_steps reads from transcripts."""
import json
import os
from pathlib import Path
import tempfile
import unittest
from unittest import mock

import signal

from e2e.fixtures import hostbudget, pool, warm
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

    def test_prewarm_installs_once_per_free_linux_host_and_again_is_the_installers_own_noop(self):
        from e2e.fixtures import browser
        calls, say, claims = [], [], []
        with mock.patch.object(browser, 'install_engine', lambda t, alias, engine: calls.append((alias, engine))):
            warm.prewarm(claims, say.append)
            self.assertEqual(sorted(calls), [('linuxpool-1', 'chromium'), ('linuxpool-2', 'chromium')], 'no Windows host')
            warm.adopt('linuxpool-1', 'a cell')
            calls.clear()
            warm.prewarm(claims, say.append)
        self.assertEqual(calls, [('linuxpool-2', 'chromium')], 'a host a cell adopted is the cell\'s')
        script = []
        with mock.patch.object(browser.sshrun, 'run_argv', lambda argv, data, timeout: script.append(argv[-1]) or (0, b'', b'')):
            browser.install_engine(mock.Mock(), 'linuxpool-2', 'chromium')
        self.assertIn('[ ! -f ok-chromium ]', script[0], 'the remote install is guarded by its marker')

    def test_a_failed_prewarm_drops_the_host_and_the_others_stay(self):
        from e2e.core import verdict as V
        from e2e.fixtures import browser
        say = []
        claims = [mock.Mock(), mock.Mock()]
        claims[0].name, claims[1].name = 'linuxpool-1', 'linuxpool-2'

        def install(t, alias, engine):
            if alias == 'linuxpool-1':
                raise V.SetupError('browser runner linuxpool-1: install playwright chromium failed (exit 5): no space')

        with mock.patch.object(browser, 'install_engine', install):
            warm.prewarm(claims, say.append)
        claims[0].release.assert_called_once()
        claims[1].release.assert_not_called()
        self.assertEqual(warm.available('linuxpool'), ['linuxpool-2'], 'a cell is not offered the failed host')
        self.assertFalse(warm.adopt('linuxpool-1', 'a cell'))
        self.assertEqual([line for line in say if 'linuxpool-1' in line and 'dropping' in line and 'no space' in line].__len__(), 1, say)
        warm.release(claims, say.append)  # the run's end frees only what is still warm: the failed one is not freed twice
        claims[0].release.assert_called_once()
        claims[1].release.assert_called_once()

    def test_prewarm_without_a_warm_pool_does_nothing(self):
        from e2e.fixtures import browser
        os.environ[warm.ENV] = ''
        with mock.patch.object(browser, 'install_engine', side_effect=AssertionError('installed')):
            warm.prewarm([], lambda text: None)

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

    def test_a_warm_host_is_not_counted_twice_as_held_by_a_golden_cell(self):
        (self.locks / 'linuxpool-1' / 'owner').write_text(warm.OWNER + 'run linuxpool\n')
        (self.locks / 'linuxpool-2' / 'owner').write_text('golden G-10 linux#1 a x1\n')
        board = 'linuxpool-1 up free\nlinuxpool-2 up free\n'
        with mock.patch.object(pool, 'parse_board', lambda text, name: [('linuxpool-1', True, False), ('linuxpool-2', True, False)]), \
                mock.patch.object(pool, 'static_hosts', lambda: {}):
            self.assertEqual(hostbudget.held_by_golden_cells(board), 1, 'the warm host is in the free list already')


class Held(unittest.TestCase):
    """fill() and release() around a run, on every exit path."""

    def setUp(self):
        self.directory = Path(tempfile.mkdtemp())
        self.freed = []
        self.made = []

        def try_claim(name, purpose, log=None):
            claim = mock.Mock()
            claim.name = name
            self.made.append(claim)
            return claim
        patches = [mock.patch.object(pool, 'try_claim', try_claim),
                   mock.patch.object(pool, 'candidates', lambda name, *a: [f'{name}-1', f'{name}-2']),
                   mock.patch.object(pool, 'free_quietly', lambda claim, log: self.freed.append(claim.name)),
                   mock.patch.dict(os.environ, {warm.ENV: ''})]
        for patcher in patches:
            patcher.start()
            self.addCleanup(patcher.stop)

    def held(self, wanted=None):
        return warm.held(self.directory / 'warm.json', wanted or {'linuxpool': 2, 'winpool': 1}, 100, 'golden warm r', lambda text: None)

    def test_the_end_of_the_block_frees_every_unadopted_host(self):
        with self.held() as claims:
            self.assertEqual(len(claims), 3)
        self.assertEqual(sorted(self.freed), ['linuxpool-1', 'linuxpool-2', 'winpool-1'])
        self.assertNotIn(warm.ENV, os.environ)

    def test_an_exception_and_ctrl_c_free_them(self):
        for error in (RuntimeError, KeyboardInterrupt):
            self.freed.clear()
            with self.assertRaises(error), self.held():
                raise error()
            self.assertEqual(len(self.freed), 3, error)

    def test_sigterm_and_sighup_end_the_block_and_free_them(self):
        for number in (signal.SIGTERM, signal.SIGHUP):
            self.freed.clear()
            before = signal.getsignal(number)
            with self.assertRaises(SystemExit) as stop, self.held():
                signal.raise_signal(number)
            self.assertEqual(stop.exception.code, 128 + number)
            self.assertEqual(len(self.freed), 3)
            self.assertEqual(signal.getsignal(number), before, 'the handlers are put back')

    def test_an_interrupt_in_the_middle_of_the_claims_frees_the_ones_already_made(self):
        calls = []

        def second_fails(name, purpose, log=None):
            calls.append(name)
            if len(calls) == 2:
                raise KeyboardInterrupt()
            claim = mock.Mock()
            claim.name = name
            return claim
        with mock.patch.object(pool, 'try_claim', second_fails), self.assertRaises(KeyboardInterrupt), self.held():
            pass
        self.assertEqual(self.freed, ['linuxpool-1'])

    def test_a_host_a_cell_adopted_is_not_freed_by_the_run(self):
        with self.held({'linuxpool': 2}) as claims:
            with warm.locked(str(self.directory / 'warm.json')) as found:
                del found['linuxpool-1']  # what adopt() does
        self.assertEqual(self.freed, ['linuxpool-2'])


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
