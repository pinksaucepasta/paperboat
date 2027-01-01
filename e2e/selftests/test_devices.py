"""Device and build fixtures against fakes: no ssh, no runners."""
import hashlib
import json
import subprocess
import os
from pathlib import Path
import tempfile
import time
import unittest
from unittest import mock

from e2e.core import verdict as V
from e2e.fixtures import build, claims, devices
from e2e.platforms import base, guard

BOARD = '''linux-1 up held 59m another job
linux-2 down FREE
linux-3 up FREE
linux-41 up FREE
mac-5 up FREE
lane2 up held 10m other
'''


REAL_CONFIGURED_HOSTNAME = guard.configured_hostname


def setUpModule():
    """No selftest reads this machine's ssh configuration."""
    resolved = mock.patch.object(guard, 'configured_hostname', lambda alias: alias.rsplit('@', 1)[-1])
    resolved.start()
    unittest.addModuleCleanup(resolved.stop)


class Done:
    def __init__(self, code=0, stdout=''):
        self.returncode, self.stdout, self.stderr = code, stdout, ''


class Recorder:
    """An SshHost stand-in that records every command."""

    def __init__(self, claimed_as, alias):
        self.claimed_as, self.alias, self.commands = claimed_as, alias, []

    def run(self, command, timeout=60, input=None):
        self.commands.append(command)
        return base.Result(0, '', '')

    def argv(self, command, tty=False):
        raise AssertionError('a process was started on a refused host')


class DestructiveGuard(unittest.TestCase):
    """A machine that is not in the list is never claimed, addressed or wiped."""

    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        path = Path(directory.name) / 'machines.tsv'
        path.write_text('linux-3 linux-3 linux\n')
        patcher = mock.patch.dict(os.environ, {'E2E_MACHINES': str(path)})
        patcher.start()
        self.addCleanup(patcher.stop)

    def drivers(self):
        from e2e.platforms import container, linux, macos, windows
        return [(linux.LinuxDevice, 'linux'), (macos.MacDevice, 'macos'), (windows.WindowsDevice, 'windows'),
                (container.ContainerDevice, 'debian')]

    def test_every_other_name_is_refused_and_named(self):
        for name in ('lane1', 'lane2', 'lane3', 'lane4', 'desk', 'ctl', 'edge1', 'myhost', 'linuxpool',
                     'linux-', 'linux-3x', 'linux-3 ', 'xlinuxpool-3', 'AZ-1', 'az1', 'my-az-1'):
            with self.assertRaisesRegex(V.SetupError, 'refusing ' + name.strip()):
                guard.require_golden(name, name)
        for name in ('', None, mock.Mock()):
            with self.assertRaisesRegex(V.SetupError, 'not claimed'):
                guard.require_golden(name, 'linux-3')

    def test_ssh_dash_g_is_read_without_connecting_and_failing_to_read_it_refuses(self):
        original = REAL_CONFIGURED_HOSTNAME
        done = subprocess.CompletedProcess([], 0, 'user runner\nhostname 20.1.2.3\nport 22\n', '')
        with mock.patch.object(guard.subprocess, 'run', return_value=done) as run:
            self.assertEqual(original('az-1'), '20.1.2.3')
            self.assertEqual(run.call_args.args[0], ['ssh', '-G', 'az-1'])
        for broken in (subprocess.CompletedProcess([], 255, 'hostname x\n', ''),
                       subprocess.CompletedProcess([], 0, 'user runner\n', '')):
            with mock.patch.object(guard.subprocess, 'run', return_value=broken), \
                    self.assertRaisesRegex(V.SetupError, 'refusing az-1'):
                original('az-1')
        with mock.patch.object(guard.subprocess, 'run', side_effect=OSError('no ssh')), \
                self.assertRaises(V.SetupError):
            original('az-1')

    def test_no_destructive_call_reaches_a_host_that_is_not_golden(self):
        for claimed_as, alias in (('desk', 'desk'), (None, 'linux-3'), ('linux-3', 'desk'), ('linux-9', 'linux-9')):
            for driver, platform in self.drivers():
                host = Recorder(claimed_as, alias)
                device = driver('x', platform, host)
                killed = []
                device._procs = [mock.Mock(kill=lambda: killed.append(1))]
                device._offline = ['system paperboatd.service']
                if hasattr(device, 'created'):
                    device.created = True
                for method in guard.DESTRUCTIVE:
                    if hasattr(device, method):
                        with self.assertRaisesRegex(V.SetupError, 'refusing', msg=(driver, method, claimed_as)):
                            getattr(device, method)()
                with self.assertRaisesRegex(V.SetupError, 'refusing'):
                    devices.ensure_clean(mock.Mock(), device)
                self.assertEqual((host.commands, killed), ([], []), (driver, claimed_as, alias))

    def test_ensure_clean_does_not_even_look_at_a_refused_host(self):
        device = mock.Mock(host=Recorder('desk', 'desk'))
        with self.assertRaisesRegex(V.SetupError, 'refusing desk'):
            devices.ensure_clean(mock.Mock(), device)
        self.assertEqual(device.method_calls, [])

    def test_every_driver_and_any_new_one_has_every_destructive_method_guarded(self):
        self.drivers()  # imports every platform

        class Later(base.PosixDevice):
            def uninstall(self):
                raise AssertionError('ran')

            def purge(self):
                raise AssertionError('ran')

            def cleanup(self):
                raise AssertionError('ran')
        seen, todo = set(), [base.Device]
        while todo:
            cls = todo.pop()
            todo += cls.__subclasses__()
            for method in guard.DESTRUCTIVE:
                found = getattr(cls, method, None)
                if found and not getattr(found, '__isabstractmethod__', False):
                    self.assertTrue(getattr(found, 'wipe_guarded', False), (cls, method))
                    seen.add(cls)
        self.assertGreaterEqual(len(seen), 5)


class SharedRunnerWait(unittest.TestCase):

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
            return ssh.SshHost('linux-0').run('true')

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


class PublishedInstaller(unittest.TestCase):
    """The one-liner with a real local shell and a file:// installer."""

    class Local:
        """Only what piped_installer uses of a device: a shell."""

        def __init__(self):
            self.commands = []

        def sh(self, script, timeout=60, input=None, env=None):
            self.commands.append(script)
            done = subprocess.run(['sh', '-c', script], capture_output=True, text=True, timeout=timeout,
                                  env={**os.environ, **(env or {})}, stdin=subprocess.DEVNULL)
            return base.Result(done.returncode, done.stdout, done.stderr, 0.0, script)

    def run_installer(self, script, options=''):
        with tempfile.TemporaryDirectory() as directory:
            source = Path(directory) / 'install.sh'
            source.write_text(script)
            device = self.Local()
            result = base.PosixDevice.piped_installer(device, source.as_uri(), options)
        return device, result

    def test_the_exit_code_stays_shs_and_the_hash_is_of_what_ran_also_on_failure(self):
        script = 'main() { echo "ran $1"; exit 3; }\nmain "$@"\n'
        device, result = self.run_installer(script, '--no-setup')
        self.assertEqual((result.code, result.stdout), (3, 'ran --no-setup\n'))
        self.assertEqual(result.installer_sha256, hashlib.sha256(script.encode()).hexdigest())
        copy = device.commands[0].split('| tee ')[1].split()[0]
        self.assertFalse(Path(copy).exists())

    def test_the_revision_is_noted_per_kind_of_user_before_anyone_checks_the_result(self):
        t = mock.Mock()
        device = mock.Mock(os='container')
        device.install_published.return_value = base.Result(1, '', 'boom', installer_sha256='ab' * 32)
        self.assertEqual(devices.published_install(t, device, 'https://x/i').code, 1)
        devices.published_install(t, device, 'https://x/i', user='pbuser')
        device.install_published.assert_called_with('https://x/i', user='pbuser')
        self.assertEqual([call.args for call in t.note.call_args_list],
                         [('installer_sha256_root', 'ab' * 32), ('installer_sha256_user', 'ab' * 32)])


class ContainerEvidence(unittest.TestCase):
    def commands(self, owner):
        from e2e.platforms import container
        seen = []

        class Host:
            alias = 'linux-0'

            def run(self, command, timeout=60, input=None):
                seen.append(command)
                return base.Result(0, '', '')
        box = container.ContainerDevice('box-debian', 'debian', Host())
        box.created, box.owner = True, owner
        if owner:
            box.pb_path = '/usr/local/bin/pb'
        with tempfile.TemporaryDirectory() as directory:
            box.collect(directory, 0)
        self.assertIsNone(box.user)
        return [command for command in seen if ' exec ' in command]

    def test_a_non_root_box_is_read_as_its_own_user_with_its_home_and_path(self):
        commands = self.commands('pbuser')
        self.assertEqual(len(commands), 7)  # daemon, diagnostics, runtime, identity, doctor, status, state
        for command in commands:
            self.assertIn('-u pbuser -e HOME=/home/pbuser', command)
            self.assertIn('/usr/local/bin:$PATH', command)
        self.assertTrue(any('/usr/local/bin/pb doctor' in command for command in commands))
        self.assertFalse(any('/root' in command for command in commands))

    def test_a_root_box_is_read_as_root(self):
        for command in self.commands(None):
            self.assertIn('-e HOME=/root', command)
            self.assertNotIn(' -u ', command.split(' sh -c ')[0])


class FakeDevice:
    label = 'machine-fake'
    host = Recorder('linux-3', 'linux-3')

    def __init__(self, states):
        self.states, self.calls = list(states), []

    def leftovers(self):
        return self.states.pop(0) if len(self.states) > 1 else self.states[0]

    def uninstall(self):
        self.calls.append('uninstall')
        return base.Result(0, '', '')

    def purge(self):
        self.calls.append('purge')


class WindowsWorkdir(unittest.TestCase):
    """The test's directory on Windows goes even when a session the test left open stands in it until pb uninstall."""

    def device(self, held_until_uninstall, never=False):
        from e2e.platforms.windows import WindowsDevice
        ran = []

        class Device(WindowsDevice):
            def sh(self, script, timeout=60, input=None, env=None):
                if 'pbe2e.0123abcd' in script:
                    ran.append('remove')
                    held = never or (held_until_uninstall and 'uninstall' not in ran)
                    return base.Result(1, 'The process cannot access the file\n', '') if held else base.Result(0, '', '')
                raise AssertionError(f'unexpected: {script[:80]}')

            def uninstall(self):
                ran.append('uninstall')
                return base.Result(0, '', '')

            def settle_leftovers(self, timeout=60):
                return []

            def come_online(self):
                pass
        host = mock.Mock(alias='win-1', claimed_as='win-1')  # a claimed pool runner, as the guard wants it
        device = Device('machine-win-1', 'windows', host, lambda result: None)
        device._workdir = r'C:\Users\r\AppData\Local\Temp\pbe2e.0123abcd'
        return device, ran

    def test_a_directory_that_goes_at_once_is_removed_once(self):
        device, ran = self.device(False)
        device.cleanup()
        self.assertEqual(ran, ['remove', 'uninstall'])

    def test_one_a_session_stands_in_is_removed_after_the_uninstall(self):
        device, ran = self.device(True)
        device.cleanup()
        self.assertEqual(ran, ['remove', 'uninstall', 'remove'])
        self.assertIsNone(device._workdir)

    def test_one_that_stays_after_the_uninstall_is_left_behind_with_windows_reason(self):
        device, ran = self.device(True, never=True)
        with self.assertRaisesRegex(AssertionError, 'pbe2e.0123abcd.*still there after pb uninstall.*cannot access'):
            device.cleanup()
        self.assertEqual(ran, ['remove', 'uninstall', 'remove'])


class RemovingTheCandidate(unittest.TestCase):
    """G-25's staged candidate: a lost connection is tried again, a real failure is not hidden."""

    def remove(self, *answers, windows=True):
        from e2e.suites.golden import g25_update as g25
        sent, answers = [], list(answers)

        def sh(script, **_):
            sent.append(script)
            answer = answers.pop(0)
            if isinstance(answer, BaseException):
                raise answer
            return base.Result(answer, '', 'ssh: Could not resolve hostname edge1' if answer == 255 else '')
        with mock.patch.object(g25.time, 'sleep') as slept:
            try:
                g25.remove(mock.Mock(is_windows=windows, sh=sh), r'C:\Users\r\pb-rollback-0a.exe')
            finally:
                self.sent, self.slept = sent, slept.call_count

    def test_a_lost_connection_is_tried_again(self):
        for windows in (True, False):
            for first in (255, V.CheckFailed('stopped answering during: ...')):
                self.remove(first, 0, windows=windows)
                self.assertEqual((len(self.sent), self.slept), (2, 1))
                self.assertEqual(self.sent[0], self.sent[1])

    def test_one_that_stays_lost_fails(self):
        with self.assertRaisesRegex(Exception, 'Could not resolve hostname'):
            self.remove(255, 255, 255, 255)
        self.assertEqual(len(self.sent), 4)
        with self.assertRaisesRegex(V.CheckFailed, 'stopped answering'):
            self.remove(*[V.CheckFailed('stopped answering')] * 4)

    def test_a_real_failure_is_not_retried(self):
        with self.assertRaises(Exception):
            self.remove(1, 0)
        self.assertEqual((len(self.sent), self.slept), (1, 0))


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
                    return base.Result(0, 'system paperboatd.service\n' if Host.asked >= active_after else '', '')
                if 'systemctl start' in command and 'status' not in command:
                    return base.Result(start_code, '', 'Job for paperboatd.service failed')
                return base.Result(0, 'unit journal line', '')
        device = LinuxDevice('machine-fake', 'linux', Host())
        device.problems = []
        device.record_problem = lambda what, text: device.problems.append(text)
        device._offline = ['system paperboatd.service']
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


class WaitOnlineNamesTheList(unittest.TestCase):
    """A machine missing from GET /v1/machines names what the list held, so a listing bug shows in the transcript."""

    def test_a_miss_lists_alias_name_and_id(self):
        class Account:
            def machines(self):
                return [{'alias': 'other-1', 'name': 'host-a', 'id': 'machine_1', 'online': True}]

        class T:
            def wait_until(self, probe, timeout, what, interval, error):
                return probe()

        with self.assertRaises(AssertionError) as raised:
            devices.wait_online(T(), Account(), 'subjec-1')
        self.assertIn("not in the machine list [('other-1', 'host-a', 'machine_1')]", str(raised.exception))
        found = devices.wait_online(T(), Account(), 'host-a')
        self.assertEqual(found['id'], 'machine_1')
