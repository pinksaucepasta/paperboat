"""fixtures/azure.py: a run starts only the deallocated VMs it needs and deallocates exactly those, whatever happens."""
import json
import os
import signal
import tempfile
import unittest
from pathlib import Path
from unittest import mock

from e2e.__main__ import azure_names
from e2e.core import meta, plan as plans, verdict as V
from e2e.fixtures import azure


class FakeAz:
    def __init__(self, power):
        self.power, self.calls = dict(power), []

    def __call__(self, *arguments, timeout=300):
        self.calls.append(arguments[:2] + (arguments[-1],) if arguments[1] in ('start', 'deallocate') else arguments[:2])
        if arguments[1] == 'list':
            return json.dumps([{'name': n, 'group': 'rg-' + n, 'power': p} for n, p in self.power.items()])
        name = arguments[arguments.index('-n') + 1]
        if arguments[1] == 'start':
            self.power[name] = azure.RUNNING
        elif arguments[1] == 'deallocate':
            self.power[name] = azure.DEALLOCATED
        return ''

    def acted(self, verb):
        return [call[2] for call in self.calls if call[1] == verb]


class Held(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.state = Path(directory.name) / 'azure.json'
        self.fake = FakeAz({'az-win-1': azure.DEALLOCATED, 'az-win-2': 'VM stopped', 'az-on': azure.RUNNING})
        for patcher in (mock.patch.object(azure, 'az', self.fake), mock.patch.object(azure, 'answers', lambda name: True)):
            patcher.start()
            self.addCleanup(patcher.stop)

    def test_starts_what_is_down_and_deallocates_only_that(self):
        with azure.held(['az-win-1', 'az-win-2', 'az-on'], log=lambda text: None, state=self.state) as started:
            self.assertEqual(sorted(started), ['az-win-1', 'az-win-2'])
            self.assertEqual(json.loads(self.state.read_text()), {'az-win-1': 'rg-az-win-1', 'az-win-2': 'rg-az-win-2'})
        self.assertEqual(sorted(self.fake.acted('start')), ['az-win-1', 'az-win-2'])
        self.assertEqual(sorted(self.fake.acted('deallocate')), ['az-win-1', 'az-win-2'])
        self.assertEqual(self.fake.power['az-on'], azure.RUNNING)  # running before the run: left as found
        self.assertEqual(json.loads(self.state.read_text()), {})

    def test_an_error_or_sigterm_in_the_run_still_deallocates(self):
        with self.assertRaises(RuntimeError):
            with azure.held(['az-win-1'], log=lambda text: None, state=self.state):
                raise RuntimeError('cell crashed')
        self.assertEqual(self.fake.power['az-win-1'], azure.DEALLOCATED)
        self.fake.power['az-win-1'] = azure.DEALLOCATED
        before = signal.getsignal(signal.SIGTERM)
        with self.assertRaises(SystemExit):
            with azure.held(['az-win-1'], log=lambda text: None, state=self.state):
                os.kill(os.getpid(), signal.SIGTERM)
        self.assertEqual(self.fake.power['az-win-1'], azure.DEALLOCATED)
        self.assertEqual(signal.getsignal(signal.SIGTERM), before)

    def test_a_vm_that_never_answers_fails_the_start_and_is_deallocated(self):
        with mock.patch.object(azure, 'answers', lambda name: name != 'az-win-2'):
            with self.assertRaisesRegex(V.SetupError, 'az-win-2 did not answer'):
                with azure.held(['az-win-1', 'az-win-2'], log=lambda text: None, state=self.state):
                    self.fail('the run must not start')
        self.assertEqual(sorted(self.fake.acted('deallocate')), ['az-win-1', 'az-win-2'])

    def test_an_unknown_name_is_setup_error_before_anything_starts(self):
        with self.assertRaisesRegex(V.SetupError, 'no Azure VM named az-nope'):
            with azure.held(['az-win-1', 'az-nope'], log=lambda text: None, state=self.state):
                pass
        self.assertEqual(self.fake.acted('start'), [])

    def test_a_vm_left_running_is_reported_and_kept_in_the_state_file(self):
        logged = []
        real = self.fake.__call__

        def stuck(*arguments, timeout=300):
            if arguments[1] == 'deallocate':
                raise V.SetupError('az vm deallocate failed')
            return real(*arguments, timeout=timeout)
        with mock.patch.object(azure, 'az', stuck):
            with azure.held(['az-win-1'], log=logged.append, state=self.state):
                pass
        self.assertTrue(any('STILL RUNNING' in line and 'az-win-1' in line for line in logged), logged)
        self.assertEqual(json.loads(self.state.read_text()), {'az-win-1': 'rg-az-win-1'})
        self.assertEqual(azure.main('stop', [], str(self.state.parent)), 0)  # the later cleanup command
        self.assertEqual(self.fake.power['az-win-1'], azure.DEALLOCATED)

    def test_nothing_named_does_nothing(self):
        with azure.held([], log=lambda text: None, state=self.state) as started:
            self.assertEqual(started, {})
        self.assertEqual(self.fake.calls, [])


    def test_a_failing_vm_list_at_the_end_still_deallocates_from_the_recorded_groups(self):
        logged = []
        real = self.fake.__call__
        calls = {'list': 0}

        def flaky(*arguments, timeout=300):
            if arguments[1] == 'list':
                calls['list'] += 1
                if calls['list'] > 1:
                    raise V.SetupError('az vm list failed')
            return real(*arguments, timeout=timeout)
        with mock.patch.object(azure, 'az', flaky):
            with azure.held(['az-win-1'], log=logged.append, state=self.state):
                pass
        self.assertEqual(self.fake.acted('deallocate'), ['az-win-1'])
        self.assertTrue(any('could not read the power states back' in line for line in logged), logged)

    def test_signals_are_ignored_while_the_vms_are_deallocated(self):
        seen = []
        real = self.fake.__call__

        def watch(*arguments, timeout=300):
            if arguments[1] == 'deallocate':
                seen.append((signal.getsignal(signal.SIGTERM), signal.getsignal(signal.SIGINT)))
            return real(*arguments, timeout=timeout)
        before = (signal.getsignal(signal.SIGTERM), signal.getsignal(signal.SIGINT))
        with mock.patch.object(azure, 'az', watch):
            with azure.held(['az-win-1'], log=lambda text: None, state=self.state):
                pass
        self.assertEqual(seen, [(signal.SIG_IGN, signal.SIG_IGN)])
        self.assertEqual((signal.getsignal(signal.SIGTERM), signal.getsignal(signal.SIGINT)), before)


class RunHolds(unittest.TestCase):
    def test_a_plan_with_the_reboot_row_holds_as_many_reboot_hosts_as_its_cells(self):
        tests = meta.collect()
        hosts = {'linuxpool': [f'az-l{n}' for n in range(1, 13)], 'winpool': ['az-w1', 'az-w2', 'az-w3']}
        with mock.patch('e2e.fixtures.pool.reboot_hosts', lambda pool=None: hosts[pool]):
            g47 = tests['G-47']
            plan = [(g47, 'linux', 1), (g47, 'linux', 2), (g47, 'windows', 1), (g47, 'macos', 1)]
            self.assertEqual(azure_names(plan, ['az-x']), ['az-x', 'az-l1', 'az-l2', 'az-l3', 'az-l4', 'az-l5', 'az-l6', 'az-w1'])
            self.assertEqual(azure_names([(tests['G-12'], 'linux', 1)], []), [])
        self.assertTrue(plans.ROWS['G-47'].reboot)


if __name__ == '__main__':
    unittest.main()
