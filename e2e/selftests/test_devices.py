"""Device, pool and build fixtures against fakes: no ssh, no runners."""
import hashlib
import json
from pathlib import Path
import tempfile
import time
import unittest
from unittest import mock

from e2e.core import verdict as V
from e2e.fixtures import build, devices, pool
from e2e.platforms import base

BOARD = '''linuxpool-1 up held 59m another lane
linuxpool-2 down FREE
linuxpool-3 up FREE
linuxpool-41 up FREE
macpool-5 up FREE
pbvm2 up held 10m other
'''


class Done:
    def __init__(self, code=0, stdout=''):
        self.returncode, self.stdout, self.stderr = code, stdout, ''


class Board(unittest.TestCase):
    def test_only_up_and_free_machines_of_the_pool_are_offered(self):
        with mock.patch.object(pool, 'run_tool', return_value=Done(stdout=BOARD)):
            self.assertEqual(pool.free_machines('linuxpool'), ['linuxpool-3', 'linuxpool-41'])
            self.assertEqual(pool.free_machines('macpool'), ['macpool-5'])

    def test_a_lease_that_ends_too_soon_is_not_offered_and_unknown_ones_come_last(self):
        with tempfile.TemporaryDirectory() as home:
            claims = Path(home) / 'linuxpool-claims'
            claims.mkdir()
            now = int(time.time())
            (claims / '3.lease').write_text(f'{now} 3\n')       # 3 h left
            (claims / '41.lease').write_text(f'{now - 3000} 1\n')  # 10 min left
            (claims / '7.lease').write_text(f'{now - 90000} 1\n')  # stale note
            with mock.patch.object(pool, 'SSH_DIR', Path(home)):
                self.assertIsNone(pool.lease_left('linuxpool-7', now))
                self.assertEqual(pool.order(['linuxpool-7', 'linuxpool-41', 'linuxpool-3'], 1800, now),
                                 ['linuxpool-3', 'linuxpool-7'])

    def test_a_runner_is_used_only_when_its_lease_provably_covers_the_cell(self):
        class Host:
            def __init__(self, stdout):
                self.stdout = stdout

            def run(self, command, timeout=0):
                return base.Result(0, self.stdout, '')
        with mock.patch.object(pool, 'lease_left', return_value=None):
            with self.assertRaises(V.SetupError):  # unknown on both sides
                pool.require_lease(Host(''), 'linuxpool-25', 600)
            with self.assertRaises(V.SetupError):  # the runner says it ends too soon
                pool.require_lease(Host('lease-left 599\n'), 'linuxpool-25', 600)
            self.assertEqual(pool.require_lease(Host('lease-left 4000\n'), 'linuxpool-25', 600), 4000)
        with mock.patch.object(pool, 'lease_left', return_value=9000):  # the runner's own answer wins over the note
            with self.assertRaises(V.SetupError):
                pool.require_lease(Host('lease-left 100\n'), 'linuxpool-25', 600)
            self.assertEqual(pool.require_lease(Host(''), 'winpool-3', 600), 9000)

    def test_a_lock_that_is_no_longer_ours_is_never_freed(self):
        with tempfile.TemporaryDirectory() as locks:
            owner = Path(locks) / 'linuxpool-3'
            owner.mkdir()
            (owner / 'owner').write_text('another lane\n')
            calls = []
            with mock.patch.object(pool, 'LOCKS', Path(locks)), \
                    mock.patch.object(pool, 'run_tool', side_effect=lambda *a, **k: calls.append(a) or Done()):
                claim = pool.Claim('linuxpool-3', 'golden-A mine')
                claim.release()
                self.assertEqual(calls, [])
                (owner / 'owner').write_text('golden-A mine\n')
                claim.release()
                self.assertEqual(calls, [('free', 'linuxpool-3')])

    def test_a_take_that_answers_another_machine_or_fails_is_not_a_claim(self):
        for answer in (Done(3, ''), Done(0, 'linuxpool-30\n')):
            with mock.patch.object(pool, 'run_tool', return_value=answer):
                self.assertIsNone(pool.try_claim('linuxpool-3', 'p'))

    def test_a_rejected_machine_is_freed_and_no_machine_is_setup_error(self):
        released = []

        class Claim:
            def __init__(self, name):
                self.name = name

            def release(self):
                released.append(self.name)

        def reject(name):
            raise V.SetupError('dirty')
        with mock.patch.object(pool, 'free_machines', return_value=['linuxpool-3']), \
                mock.patch.object(pool, 'try_claim', side_effect=lambda name, *a: Claim(name)), \
                mock.patch.object(pool.time, 'sleep'):
            with self.assertRaises(V.SetupError):
                pool.claim_prepared('linuxpool', 60, 'p', reject, wait=0)
        self.assertEqual(released, ['linuxpool-3'])


class SharedRunnerWait(unittest.TestCase):
    def test_all_claims_of_a_cell_wait_out_of_one_budget(self):
        from e2e.core.context import RunnerWait
        patience, slept = RunnerWait(90), []
        with mock.patch.object(pool, 'free_machines', return_value=[]), \
                mock.patch('e2e.core.context.time.sleep', side_effect=slept.append):
            for _ in range(2):  # the second claim of the cell gets only what the first left: nothing
                with self.assertRaises(V.SetupError):
                    pool.claim_prepared('linuxpool', 60, 'p', lambda name: name, patience=patience)
        self.assertEqual(slept, [30, 30, 30])
        self.assertFalse(patience.waiting)

    def test_waiting_for_a_runner_is_not_setup_time(self):
        from e2e.core import cell
        killed = []

        class Stop:
            ticks = 0

            def wait(self, seconds):
                Stop.ticks += 1
                return Stop.ticks > 8
        t = mock.Mock()
        t._setup_depth, t.test.timeout = 1, 5
        t.runner_wait.waiting = True
        clock = iter(range(0, 1000, 100))  # 100 s per tick
        with mock.patch.object(cell, 'SETUP_BUDGET', 250), \
                mock.patch.object(cell.time, 'monotonic', side_effect=lambda: next(clock)), \
                mock.patch.object(cell.os, 'kill', side_effect=lambda *a: killed.append(a)):
            cell._watchdog(t, Stop())
            self.assertEqual(killed, [])  # 800 s of waiting, none of it counted
            clock, Stop.ticks = iter(range(0, 1000, 100)), 0
            t.runner_wait.waiting = False
            cell._watchdog(t, Stop())
        self.assertEqual(len(killed), 1)  # the same time spent not waiting ends the cell


class CleanOffline(unittest.TestCase):
    def run_check(self, surfaces, bound=0.5, give_up=1.5):
        from e2e.suites.golden import lifecycle
        t = mock.Mock()

        def check(condition, message):
            if not condition:
                raise V.CheckFailed(message)
        t.check.side_effect = check
        try:
            lifecycle.clean_offline(t, time.monotonic(), surfaces, bound=bound, give_up=give_up)
        finally:
            self.notes = {call.args[0]: call.args[1] for call in t.note.call_args_list}
        return self.notes

    def test_the_bound_is_ten_seconds_and_every_surface_offline_in_time_passes(self):
        from e2e.suites.golden import lifecycle
        self.assertEqual(lifecycle.CLEAN_OFFLINE_BOUND, 10)
        notes = self.run_check({'account': lambda: True, 'page': lambda: 0.4})
        self.assertEqual(notes['offline_seconds_page'], 0.4)
        self.assertLess(notes['offline_seconds_account'], 1)

    def test_a_late_surface_fails_and_every_miss_is_named(self):
        answers = iter([False, True])  # asked again a second later: after the bound

        def never():
            raise AssertionError('online=True')
        with self.assertRaises(V.CheckFailed) as raised:
            self.run_check({'ok': lambda: True, 'late': lambda: next(answers), 'stuck': never, 'slow page': lambda: 12.0})
        message = str(raised.exception)
        # every measured time is in the result although the check failed
        self.assertEqual(self.notes['offline_seconds_slow page'], 12.0)
        self.assertEqual(self.notes['offline_seconds_stuck'], 'not within 1.5s')
        self.assertGreater(self.notes['offline_seconds_late'], 0.5)
        for expected in ('late: Offline only after', 'stuck: still not Offline', 'slow page: Offline only after 12.0s'):
            self.assertIn(expected, message)
        self.assertNotIn('ok:', message)
        self.assertEqual(V.classify(raised.exception, False), V.FAIL)

    def test_a_broken_harness_stays_setup_fail(self):
        def broken():
            raise V.SetupError('no browser')
        with self.assertRaises(V.SetupError):
            self.run_check({'page': broken})

    def test_the_checks_start_as_soon_as_the_stop_returns_and_before_it_is_verified(self):
        order = []

        class Machine:
            label, _offline, stopped_at = 'machine-fake', None, None
            _services = staticmethod(lambda: ['unit'])
            _stop_services = staticmethod(lambda services: order.append('stop'))
            _until_stopped = staticmethod(lambda timeout: order.append('verify') or [])
            running = staticmethod(lambda: [])
            _log = staticmethod(lambda result: None)
        machine = Machine()
        with mock.patch.object(base.time, 'sleep'):
            base.Device.go_offline(machine, then=lambda stopped_at: order.append(('check', stopped_at is not None)))
        self.assertEqual(order, ['stop', ('check', True), 'verify'])


class PoweringOff(unittest.TestCase):
    REFUSAL = (b'System is going down. Unprivileged users are not permitted to log in anymore. For technical details, '
               b'see pam_nologin(8).\n\nConnection closed by UNKNOWN port 65535\n')

    def run_ssh(self, code, stdout=b'', stderr=b''):
        from e2e.platforms import ssh
        done = mock.Mock(returncode=code, stdout=stdout, stderr=stderr)
        with mock.patch.object(ssh.subprocess, 'run', return_value=done):
            return ssh.SshHost('linuxpool-0').run('true')

    def test_a_login_refused_because_the_host_is_going_down_is_setup_fail(self):
        with self.assertRaises(V.SetupError) as raised:
            self.run_ssh(255, stderr=self.REFUSAL)
        self.assertEqual(V.classify(raised.exception, False), V.SETUP_FAIL)

    def test_every_other_failure_stays_the_commands_own_and_fails_the_check(self):
        for code, stdout, stderr in ((1, b'', b'pb: operation failed'), (255, b'', b'Connection refused'),
                                     (255, b'', b'Connection to host closed by remote host.'),
                                     (1, b'', self.REFUSAL), (255, self.REFUSAL, b'')):
            result = self.run_ssh(code, stdout, stderr)
            with self.assertRaises(V.CheckFailed) as raised:
                result.ok()
            self.assertEqual(V.classify(raised.exception, False), V.FAIL)


class FakeDevice:
    label = 'machine-fake'

    def __init__(self, states):
        self.states, self.calls = list(states), []

    def leftovers(self):
        return self.states.pop(0) if len(self.states) > 1 else self.states[0]

    def uninstall(self):
        self.calls.append('uninstall')
        return base.Result(0, '', '')

    def purge(self):
        self.calls.append('purge')


class Fresh(unittest.TestCase):
    def test_a_clean_machine_is_not_touched(self):
        device = FakeDevice([[]])
        devices.ensure_clean(mock.Mock(), device)
        self.assertEqual(device.calls, [])

    def test_a_machine_that_stays_dirty_is_rejected(self):
        device = FakeDevice([['binary /x']])
        with self.assertRaises(V.SetupError):
            devices.ensure_clean(mock.Mock(), device)
        self.assertEqual(device.calls, ['uninstall', 'purge'])


class ComingOnline(unittest.TestCase):
    def device(self, start_code, active_after):
        from e2e.platforms.linux import LinuxDevice

        class Host:
            alias = 'fake'
            asked = 0

            def run(self, command, timeout=60, input=None):
                if 'list-units' in command:
                    Host.asked += 1
                    return base.Result(0, 'system paperboat-hostd.service\n' if Host.asked >= active_after else '', '')
                if 'systemctl start' in command and 'status' not in command:
                    return base.Result(start_code, '', 'Job for paperboat-hostd.service failed')
                return base.Result(0, 'unit journal line', '')
        device = LinuxDevice('machine-fake', 'linux', Host())
        device.problems = []
        device.record_problem = lambda what, text: device.problems.append(text)
        device._offline = ['system paperboat-hostd.service']
        return device

    def test_a_failed_start_is_recorded_even_when_the_service_comes_back(self):
        device = self.device(start_code=1, active_after=2)
        with mock.patch('e2e.platforms.base.time.sleep'):
            device.come_online(timeout=30)
        self.assertEqual(len(device.problems), 1)
        self.assertIn('unit journal line', device.problems[0])

    def test_a_service_that_never_comes_back_fails_the_check_with_the_failure_recorded(self):
        device = self.device(start_code=1, active_after=10 ** 6)
        with mock.patch('e2e.platforms.base.time.sleep'), self.assertRaises(V.CheckFailed):
            device.come_online(timeout=0)
        self.assertEqual(len(device.problems), 1)


class Receipts(unittest.TestCase):
    def test_the_last_pretty_printed_object_wins(self):
        text = 'step one\n{"a": 1}\nmore\n{\n  "ok": true,\n  "data": {"x": 2}\n}\n'
        self.assertEqual(base.last_object(text), {'ok': True, 'data': {'x': 2}})

    def test_no_object_is_a_failed_check(self):
        with self.assertRaises(V.CheckFailed):
            base.Result(0, 'nothing here', '').json()


class Build(unittest.TestCase):
    def manifest(self, directory, commit):
        artifacts = {}
        for name in build.BINARIES:
            (directory / name).write_bytes(name.encode())
            artifacts[name] = {'sha256': hashlib.sha256(name.encode()).hexdigest()}
        path = directory / 'manifest.json'
        path.write_text(json.dumps({'commit': commit, 'version': 'dev-abc', 'artifacts': artifacts}))
        return path

    def test_a_build_of_another_commit_or_a_changed_binary_is_refused(self):
        with tempfile.TemporaryDirectory() as temporary:
            path = self.manifest(Path(temporary), 'a' * 40)
            self.assertEqual(build.verify(path, 'a' * 40)['version'], 'dev-abc')
            with self.assertRaises(V.SetupError):
                build.verify(path, 'b' * 40)
            (Path(temporary) / 'pb-linux-amd64').write_bytes(b'other')
            with self.assertRaises(V.SetupError):
                build.verify(path, 'a' * 40)

    def test_a_stale_published_release_is_setup_fail_unless_dry_run(self):
        t = mock.Mock()
        with mock.patch.object(build, 'latest_release', return_value='2026.11.27.3'), \
                mock.patch.object(build, 'info', return_value={'commit': 'a' * 40}), \
                mock.patch.object(build, 'release_differs', return_value=['cli/x.go']):
            with mock.patch.dict('os.environ', {}, clear=True), self.assertRaises(V.SetupError):
                build.check_published(t)
            with mock.patch.dict('os.environ', {'E2E_ALLOW_STALE_RELEASE': '1'}, clear=True):
                self.assertEqual(build.check_published(t), '2026.11.27.3')
            t.note.assert_any_call('stale_release', '2026.11.27.3')


class ControlTransport(unittest.TestCase):
    def test_a_terminal_session_passes_the_detach_keys_through(self):
        from e2e.platforms.ssh import SshHost
        argv = SshHost('host').argv('cmd', tty=True)
        self.assertEqual(argv[argv.index('-e') + 1], 'none')
        self.assertLess(argv.index('-e'), argv.index('host'))
        self.assertNotIn('-tt', SshHost('host').argv('cmd'))


if __name__ == '__main__':
    unittest.main()
