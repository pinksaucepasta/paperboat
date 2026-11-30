"""G-09's two stops, driven through the row's own body with fake devices: `pb service stop` everywhere, then on
Windows back Online and an OS stop, each judged on its own."""
from pathlib import Path
import tempfile
import time
import unittest
from unittest import mock

from e2e.core import meta, verdict as V
from e2e.core.context import T
from e2e.platforms import base
from e2e.suites.golden import g09_presence as g09, lifecycle


class Machine:
    def __init__(self, events, windows):
        self.events, self.is_windows, self.name = events, windows, 'host-fake'
        self.stopped_at = None

    def daemon_stop(self):
        self.events.append('pb service stop')

    def daemon_start(self):
        self.events.append('pb service start')

    clean_stop = base.Device.clean_stop

    def go_offline(self, then=None):
        self.events.append('OS stop')
        then(time.monotonic())


class Flow(unittest.TestCase):
    def run_row(self, platform, late=(), unstartable=False):
        events = []
        machine = Machine(events, platform == 'windows')
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        test = meta.Test('G-09', 'self test', (platform,), ('x',), 60, (), {'offline-target': 'x'}, False, __name__,
                         g09.run)
        t = T(test, platform, 'selftest', 1, Path(directory.name) / 'cell')

        class Console:
            def run(self, script, args, **_):
                events.append(f'console online={args["online"]}')

        t.account, t.browser = lambda *a: object(), lambda *a: Console()

        class Watch:
            def __init__(self, t, console, machine_id, name, version, shown, kind):
                events.append(f'watch {kind}')

            def probe(self, stopped_at):
                return lambda: 1.0

            def finish(self):
                events.append('watch done')

        def judge(t, stopped_at, surfaces, kind='', what=''):
            events.append(f'judge {kind}: {",".join(sorted(surfaces))}')
            t.check(kind not in late, f'late after {what}')

        def back(t, account, name):
            events.append('Online again')
            if unstartable:
                raise V.CheckFailed('did not come back')
        record = {'id': 'm1', 'online': True, 'platform': 'darwin' if platform == 'macos' else platform,
                  'architecture': 'amd64', 'pb_version': 'v9', 'availability': {'observed_at': 'now'}}
        with mock.patch.object(g09.common, 'pairs', return_value=[(object(), machine)]), \
                mock.patch.object(lifecycle, 'installed_version', return_value='v9'), \
                mock.patch.object(lifecycle, 'cli_machine', return_value=record), \
                mock.patch.object(lifecycle, 'clean_offline', judge), \
                mock.patch.object(lifecycle, 'wait_online', back), \
                mock.patch.object(lifecycle, 'hostd_up', lambda t, device: events.append('hostd up')), \
                mock.patch.object(g09, 'machine_status', return_value={'runtime_state': 'ready', 'id': 'm1'}), \
                mock.patch.object(g09, 'ConsoleWatch', Watch):
            problem = None
            try:
                g09.run(t)
            except V.CheckFailed as error:
                problem = error
        first = events.index('watch clean_stop')
        return events[first:], t, problem

    SURFACES = 'account,cli_list,cli_status,console'

    def test_linux_and_macos_stop_once_with_pb_service_stop(self):
        for platform in ('linux', 'macos'):
            events, t, problem = self.run_row(platform)
            self.assertEqual(events, ['watch clean_stop', 'pb service stop', f'judge clean_stop: {self.SURFACES}',
                                      'watch done', 'console online=False'])
            self.assertEqual((problem, t.failed_steps), (None, []))

    def test_windows_comes_back_online_between_pb_service_stop_and_the_os_stop(self):
        events, t, problem = self.run_row('windows')
        self.assertEqual(events, ['watch clean_stop', 'pb service stop', f'judge clean_stop: {self.SURFACES}',
                                  'watch done', 'console online=False', 'pb service start', 'Online again', 'hostd up',
                                  'watch os_stop', 'OS stop', f'judge os_stop: {self.SURFACES}', 'watch done'])
        self.assertEqual((problem, t.failed_steps), (None, []))

    def test_either_stop_failing_does_not_hide_the_other(self):
        for late, failed in ((('clean_stop',), ['after the clean stop']), (('os_stop',), ['OS stop']),
                             (('clean_stop', 'os_stop'), ['after the clean stop', 'OS stop'])):
            events, t, problem = self.run_row('windows', late=late)
            self.assertIn(f'judge os_stop: {self.SURFACES}', events)
            self.assertEqual(events.count('watch done'), 2)
            self.assertEqual([step['step'][:len(want)] for step, want in zip(t.failed_steps, failed)], failed)
            self.assertEqual(len(t.failed_steps), len(failed))
            self.assertIsNone(problem)

    def test_a_machine_that_does_not_come_back_stops_the_row_before_the_os_stop(self):
        events, t, problem = self.run_row('windows', late=('clean_stop',), unstartable=True)
        self.assertNotIn('OS stop', events)
        self.assertIsNotNone(problem)
        self.assertEqual(len(t.failed_steps), 1)


class TwoStops(unittest.TestCase):
    def test_each_stop_keeps_its_own_measured_seconds_and_is_named_when_late(self):
        notes = {}
        t = type('Fake', (), {'note': lambda self, k, v: notes.__setitem__(k, v),
                              'check': lambda self, ok, message: None if ok else (_ for _ in ()).throw(V.CheckFailed(message))})()
        lifecycle.clean_offline(t, time.monotonic(), {'account': lambda: 2.0}, kind='clean_stop')
        with self.assertRaisesRegex(V.CheckFailed, 'after the OS stop, Offline must show within 10s'):
            lifecycle.clean_offline(t, time.monotonic(), {'account': lambda: 30.0}, kind='os_stop', what='the OS stop')
        lifecycle.clean_offline(t, time.monotonic(), {'account': lambda: 3.0})
        self.assertEqual(notes, {'offline_seconds_clean_stop_account': 2.0, 'offline_seconds_os_stop_account': 30.0,
                                 'offline_seconds_account': 3.0})


if __name__ == '__main__':
    unittest.main()
