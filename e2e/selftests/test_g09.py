"""G-09's two stops, driven through the row's own body with fake devices: `pb daemon stop` everywhere, then on
Windows back Online and an OS stop, each judged on its own; and the Windows-only steps after the OS stop (the
guard's persistent denial, `pb daemon start` undoing the SCM stop, a failing login-user child failing the repair),
each with its sabotage switch shown to fail its own step."""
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
        self.workdir = 'C:\\fake-work'
        self.scm_running = True
        self.user_logs_broken = False

    def daemon_stop(self):
        self.events.append('pb daemon stop')

    def daemon_start(self):
        self.events.append('pb daemon start')

    clean_stop = base.Device.clean_stop

    def go_offline(self, then=None):
        self.events.append('OS stop')
        self.scm_running = False
        then(time.monotonic())

    def service_manager_state(self):
        return {'Paperboat': {'state': 'Running' if self.scm_running else 'Stopped', 'pid': 1, 'start': 'Auto'}}

    def path(self, *parts):
        return '\\'.join(str(part).rstrip('\\') for part in parts)

    def write(self, path, data):
        pass

    def exists(self, path):
        return True

    def sh(self, script, timeout=60, **_):
        if 'Invoke-CimMethod' in script:
            self.events.append('guard listener started')
            return base.Result(0, '54321\n', '')
        if 'BeginConnect' in script:
            self.events.append('guard probe')
            if "'127.0.0.1'" in script:  # the unprotected-address sabotage: the connection succeeds
                return base.Result(0, f'pbe2e-got HTTP/1.1 200 OK\r\n\r\n{g09.DENIAL_BODY}\n', '')
            return base.Result(0, 'pbe2e-denied connect refused\n', '')
        if 'Stop-Process' in script:
            self.events.append('guard listener stopped')
            return base.Result(0, '', '')
        if 'New-Item -ItemType File' in script:
            self.events.append('userdir broken')
            self.user_logs_broken = True
            return base.Result(0, 'pbe2e-userlogs-broken\n', '')
        if 'Move-Item -LiteralPath $parked' in script:
            self.events.append('userdir restored')
            self.user_logs_broken = False
            return base.Result(0, '', '')
        return base.Result(0, '', '')

    def pb(self, *args, timeout=60, **_):
        self.events.append('pb ' + ' '.join(args))
        if args[:2] == ('daemon', 'start'):
            self.scm_running = True
            return base.Result(0, 'Paperboat daemon is running\n', '')
        if args[:2] == ('doctor', '--repair'):
            if self.user_logs_broken:
                return base.Result(1, '', 'Paperboat could not repair the installation: the repair did not finish\n')
            return base.Result(0, '', '')
        return base.Result(0, '', '')


class Flow(unittest.TestCase):
    def run_row(self, platform, late=(), unstartable=False, broken=''):
        events = []
        machine = Machine(events, platform == 'windows')
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        test = meta.Test('G-09', 'self test', (platform,), ('x',), 60, (), dict(g09.run.golden.breaks), False,
                         __name__, g09.run)
        t = T(test, platform, 'selftest', 1, Path(directory.name) / 'cell', broken=broken)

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

        def back(t, account, name, timeout=None):
            events.append('Online again')
            if unstartable or not machine.scm_running:
                raise V.CheckFailed('did not come back')
        record = {'id': 'm1', 'online': True, 'platform': 'darwin' if platform == 'macos' else platform,
                  'architecture': 'amd64', 'pb_version': 'v9', 'availability': {'observed_at': 'now'}}
        with mock.patch.object(g09.common, 'pairs', return_value=[(object(), machine)]), \
                mock.patch.object(lifecycle, 'installed_version', return_value='v9'), \
                mock.patch.object(lifecycle, 'cli_machine', return_value=record), \
                mock.patch.object(lifecycle, 'clean_offline', judge), \
                mock.patch.object(lifecycle, 'wait_online', back), \
                mock.patch.object(lifecycle, 'host_up', lambda t, device: events.append('host up')), \
                mock.patch.object(lifecycle, 'clean_doctor', lambda t, device: events.append('doctor clean')), \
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
            self.assertEqual(events, ['watch clean_stop', 'pb daemon stop', f'judge clean_stop: {self.SURFACES}',
                                      'watch done', 'console online=False'])
            self.assertEqual((problem, t.failed_steps), (None, []))

    def test_windows_comes_back_online_between_pb_service_stop_and_the_os_stop(self):
        events, t, problem = self.run_row('windows')
        self.assertEqual(events, ['watch clean_stop', 'pb daemon stop', f'judge clean_stop: {self.SURFACES}',
                                  'watch done', 'console online=False', 'pb daemon start', 'Online again', 'host up',
                                  'watch os_stop', 'OS stop', f'judge os_stop: {self.SURFACES}', 'watch done',
                                  'guard listener started', 'guard probe', 'guard listener stopped',
                                  'pb daemon start', 'Online again', 'host up',
                                  'userdir broken', 'pb doctor --repair', 'userdir restored', 'pb doctor --repair',
                                  'Online again', 'doctor clean'])
        self.assertEqual((problem, t.failed_steps), (None, []))

    def test_unprotected_address_fails_the_denial_step_and_recovery_still_runs(self):
        events, t, problem = self.run_row('windows', broken='unprotected-address')
        self.assertIsNone(problem)
        self.assertEqual(len(t.failed_steps), 1)
        self.assertTrue(t.failed_steps[0]['step'].startswith("the guard's persistent denial"))
        self.assertIn('pb daemon start', events)
        self.assertIn('doctor clean', events)

    def test_skipping_pb_daemon_start_fails_the_recovery_step(self):
        events, t, problem = self.run_row('windows', broken='daemon-start-skipped')
        self.assertIsNotNone(problem)
        self.assertEqual(events.count('pb daemon start'), 1)  # the one after the clean stop
        self.assertNotIn('pb doctor --repair', events)
        self.assertTrue(t.steps[-1].startswith('back Online after pb daemon start'))

    def test_an_unbroken_userdir_fails_the_repair_step(self):
        events, t, problem = self.run_row('windows', broken='userdir-not-broken')
        self.assertIsNotNone(problem)
        self.assertNotIn('userdir broken', events)
        self.assertEqual(events.count('pb doctor --repair'), 1)
        self.assertTrue(t.steps[-1].startswith('a failing login-user child'))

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


class WindowsSteps(unittest.TestCase):
    def test_the_row_declares_the_new_breaks_and_asserts(self):
        declared = g09.run.golden
        self.assertEqual(set(declared.breaks), {'offline-target', 'unprotected-address', 'daemon-start-skipped',
                                                 'userdir-not-broken'})
        text = ' '.join(declared.asserts)
        self.assertIn('127.100.0.0/16', text)
        self.assertIn('pb daemon start', text)
        self.assertIn('login-user child', text)

    def test_denial_probe_outcome(self):
        self.assertTrue(g09.probe_denied('pbe2e-denied Access is denied'))
        self.assertTrue(g09.probe_denied('pbe2e-denied connect timed out'))
        self.assertFalse(g09.probe_denied(f'pbe2e-got HTTP/1.1 200 OK\r\n\r\n{g09.DENIAL_BODY}'))
        self.assertFalse(g09.probe_denied(''))
        self.assertTrue(g09.probe_reached(f'noise {g09.DENIAL_BODY} noise'))

    def test_denial_listener_and_probe_scripts(self):
        listener = g09.denial_listener_script('127.100.0.250')
        self.assertIn("'127.100.0.250'", listener)
        self.assertIn('port.tmp', listener)
        self.assertIn(g09.DENIAL_BODY, listener)
        probe = g09.denial_probe_script('127.100.0.250', 1234)
        self.assertIn('BeginConnect', probe)
        self.assertIn('1234', probe)
        self.assertIn('pbe2e-denied', probe)
        self.assertIn('pbe2e-got', probe)

    def test_user_logs_break_and_restore_scripts(self):
        broken = g09.break_user_logs_script('logs.pbe2e-parked-abc')
        restored = g09.restore_user_logs_script('logs.pbe2e-parked-abc')
        self.assertIn(r"'Paperboat\user\logs'", broken)
        self.assertIn("'logs.pbe2e-parked-abc'", broken)
        self.assertIn('New-Item -ItemType File', broken)
        self.assertIn('Move-Item -LiteralPath $logs -Destination $parked', broken)
        self.assertIn('Move-Item -LiteralPath $parked -Destination $logs', restored)
        self.assertIn('Remove-Item -Force -LiteralPath $logs', restored)
        self.assertIn('PSIsContainer', restored)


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
