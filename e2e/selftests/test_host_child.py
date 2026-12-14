"""Every "the service is back" claim proves paperboatd's host child (`pb daemon __host`). The macOS fixture is what
discovery's G-25 copy 2 collected after its update (build 723bf998): pb service status all green, hostd without a
process. The drivers are the real ones; only what the device's shell answers is made up."""
import inspect
import json
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest import mock

from e2e.core import meta, verdict as V
from e2e.core.context import T
from e2e.platforms import base, container, linux, macos, windows
from e2e.suites.golden import (g04_install_linux, g05_install_macos, g06_install_windows, g07_docker, g08_pair,
                               g09_presence, g25_update, g26_uninstall, g27_doctor, lifecycle)

AGENT = 'com.pinksaucepasta.paperboatd'
SERVICE_STATUS = ('{"schema_version":"1.0","ok":true,"data":{"host_services_running":true,"service":"paperboatd",'
                  '"status":"running"}}')


def evidence(daemon='58926', host='\n'):
    """launchctl list (paperboatd the only job), an empty line, then the host child processes."""
    return f'''{daemon}\t0\t{AGENT}\n{host}'''


def mac(listing):
    device = macos.MacDevice.__new__(macos.MacDevice)
    device.label = 'the Mac'
    device.sh = lambda script, **_: base.Result(0, listing, '', 0.0, script)
    device.pb = lambda *args, **_: base.Result(0, SERVICE_STATUS, '', 0.0, 'pb ' + ' '.join(args))
    return device


def of(kind, stdout):
    device = kind.__new__(kind)
    device.label = 'the machine'
    device.sh = lambda script, **_: base.Result(0, stdout, '', 0.0, script)
    return device


class States:
    """A device whose host child is, one read after another, the given processes (the last one stays)."""
    label = 'the machine'

    def __init__(self, *pids):
        self.pids, self.reads = list(pids), 0

    def host_state(self):
        pid = self.pids[min(self.reads, len(self.pids) - 1)]
        self.reads += 1
        return {'pid': pid, 'detail': f'pid={pid}'}


class Case(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        test = meta.Test('G-25', 'self test', ('macos',), ('x',), 60, (), {'x': 'x'}, False, __name__, g25_update.run)
        self.t = T(test, 'macos', 'selftest', 1, Path(directory.name) / 'cell')
        self.t.pause = lambda seconds, why: None


class Mac(Case):
    def test_discovery_copy_2_is_not_running_though_pb_service_status_is_green(self):
        device = mac(evidence())  # paperboatd has a pid, its host child does not exist
        self.assertIn('"status":"running"', device.pb('service', 'status', '--json').stdout)
        self.assertEqual(device.host_state()['pid'], 0)
        with self.assertRaisesRegex(V.CheckFailed, 'the host child is not running.*host child pids \\[\\]'):
            lifecycle.host_up(self.t, device, timeout=0)
        once = lambda t, d, what='', timeout=0, real=lifecycle.host_up: real(t, d, what, 0)
        with mock.patch.object(lifecycle, 'host_up', once):
            with self.assertRaisesRegex(V.CheckFailed, 'the host child is not running'):
                lifecycle.service_running(self.t, device)

    def test_a_host_child_without_the_daemon_job_is_not_running(self):
        state = mac('\nhost 612\n').host_state()
        self.assertEqual(state['pid'], 0)
        self.assertIn(f'no {AGENT} job is loaded', state['detail'])

    def test_a_daemon_job_without_a_pid_is_not_running(self):
        self.assertEqual(mac(evidence(daemon='-', host='\nhost 612\n')).host_state()['pid'], 0)

    def test_the_daemon_job_and_a_host_child_count(self):
        live = mac(evidence(host='\nhost 612\nhost 700\n'))
        self.assertEqual(lifecycle.host_up(self.t, live, timeout=0)['pid'], 612)


class Stays(Case):
    def test_a_relaunched_process_is_a_crash_loop_not_running(self):
        with self.assertRaisesRegex(V.CheckFailed, 'did not stay up for 12 s: pid=10 then pid=11'):
            lifecycle.host_up(self.t, States(10, 11), timeout=0)
        with self.assertRaisesRegex(V.CheckFailed, 'did not stay up'):
            lifecycle.host_up(self.t, States(10, 0), timeout=0)

    def test_one_restart_then_steady_passes(self):
        with mock.patch('time.sleep'):
            self.assertEqual(lifecycle.host_up(self.t, States(10, 11, 11, 11), timeout=30)['pid'], 11)

    def test_it_waits_longer_than_the_relaunch_delays(self):
        self.assertGreater(lifecycle.HOST_STAYS, 10)


class Platforms(unittest.TestCase):
    def test_systemd(self):
        live = of(linux.LinuxDevice, 'Id=paperboatd.service MainPID=812 ActiveState=active SubState=running \nhost 830\n')
        self.assertEqual(live.host_state()['pid'], 830)
        looping = of(linux.LinuxDevice, 'Id=paperboatd.service MainPID=0 ActiveState=activating SubState=auto-restart \nhost 830\n')
        self.assertEqual(looping.host_state()['pid'], 0)  # a child that outlives a restarting paperboatd is not running
        self.assertIn('activating/auto-restart', looping.host_state()['detail'])
        childless = of(linux.LinuxDevice, 'Id=paperboatd.service MainPID=812 ActiveState=active SubState=running \n')
        self.assertEqual(childless.host_state()['pid'], 0)
        self.assertIn('host child pids []', childless.host_state()['detail'])
        gone = of(linux.LinuxDevice, '\n')
        self.assertEqual(gone.host_state()['pid'], 0)

    def test_the_linux_script_finds_paperboatd_and_only_the_host_child(self):
        with tempfile.TemporaryDirectory() as directory:
            fake = Path(directory) / 'systemctl'
            fake.write_text('#!/bin/sh\necho "$*" >&2; printf "Id=paperboatd.service\\nMainPID=5\\nActiveState=active\\nSubState=running\\n"\n')
            fake.chmod(0o755)
            fakeps = Path(directory) / 'ps'
            fakeps.write_text('#!/bin/sh\ncat <<EOF\n  7 /usr/local/bin/pb daemon\n 21 /usr/local/bin/pb daemon __host\n'
                              ' 30 /usr/local/bin/pb daemon __host worker --socket s\n 44 sh -c echo daemon __host x\nEOF\n')
            fakeps.chmod(0o755)
            done = subprocess.run(['sh', '-c', linux.LinuxDevice.HOST], capture_output=True, text=True, check=True,
                                  env={'PATH': f'{directory}:/usr/bin:/bin'}, timeout=30)
        self.assertIn('show paperboatd.service', done.stderr)
        self.assertEqual(of(linux.LinuxDevice, done.stdout).host_state()['pid'], 21)

    def test_windows_judges_the_service_and_its_host_child(self):
        def device(*rows):
            return of(windows.WindowsDevice, ''.join(row + '\n' for row in rows))
        self.assertEqual(device('Paperboat|Running|42|Auto', 'PaperboatSshd|Running|43|Auto').service_manager_state()['Paperboat']['pid'], 42)
        # sh answers the service listing and the process listing alike in this fake: the rows are the host child's
        live = of(windows.WindowsDevice, 'Paperboat|Running|42|Auto\nhost 51\n')
        self.assertEqual(live.host_state()['pid'], 51)
        stopped = of(windows.WindowsDevice, 'Paperboat|Stopped|0|Auto\nhost 51\n').host_state()
        self.assertEqual(stopped['pid'], 0)
        self.assertIn('Stopped', stopped['detail'])
        self.assertEqual(of(windows.WindowsDevice, '').host_state()['pid'], 0)

    def test_the_container_script_finds_only_the_host_child(self):
        with tempfile.TemporaryDirectory() as directory:
            for pid, argv in {'7': ['pb', 'daemon', '--foreground'], '21': ['/usr/local/bin/pb', 'daemon', '__host'],
                              '30': ['pb', 'daemon', '__host', 'worker', '--socket', 's'],
                              '44': ['sh', '-c', 'echo daemon __host ']}.items():
                (Path(directory) / pid).mkdir()
                (Path(directory) / pid / 'cmdline').write_bytes(b''.join(word.encode() + b'\0' for word in argv))
            script = container.ContainerDevice.HOST.replace('/proc/', directory + '/')
            done = subprocess.run(['sh', '-c', script], capture_output=True, text=True, check=True, timeout=30)
        self.assertEqual(done.stdout.split(), ['21'])
        self.assertEqual(of(container.ContainerDevice, done.stdout).host_state()['pid'], 21)
        self.assertEqual(of(container.ContainerDevice, '').host_state()['pid'], 0)


class Rows(unittest.TestCase):
    def test_every_row_that_says_the_service_is_back_proves_the_host_child(self):
        for module in (g07_docker, g08_pair, g09_presence, g25_update, g26_uninstall, g27_doctor):
            self.assertIn('lifecycle.host_up(', inspect.getsource(module), module.__name__)
        for module in (g04_install_linux, g05_install_macos, g06_install_windows):
            self.assertIn('lifecycle.service_running(', inspect.getsource(module), module.__name__)
        self.assertIn('host_up(', inspect.getsource(lifecycle.service_running))


if __name__ == '__main__':
    unittest.main()


class WindowsPairConfirmsTheAccount(unittest.TestCase):
    """The elevated Windows pb pair outside a terminal asks for --yes --account: the harness answers with the account
    pb names, once, and never retries a pair that failed for another reason."""

    def pair_with(self, *results):
        device = windows.WindowsDevice.__new__(windows.WindowsDevice)
        device.label, device.name, device.machine_id = 'the machine', None, None
        device.sh = lambda script, **_: base.Result(0, r'C:\Users\a\.pb-e2e-token-1', '', 0.0, script)
        calls, answers = [], list(results)
        def pb(*args, **_):
            calls.append(args)
            return answers.pop(0)
        device.pb = pb
        return device, calls

    def test_an_account_question_is_answered_once(self):
        account = 'user_8f1939da-8875-405d-a218-20148ae0766d'
        asked = base.Result(1, '{"ok":false,"error":{"message":"cause: pb pair asks an administrator to confirm the account '
                               f'managed SSH trusts; outside a terminal pass --yes --account {account}"}}', '')
        paired = base.Result(0, '{"ok":true,"data":{"machine_id":"machine_ef9133cd-0542-42ce-9f89-9ef95e6d7846"}}', '')
        device, calls = self.pair_with(asked, paired)
        self.assertEqual(device.pair('subjec-1', 'pbe_token').code, 0)
        self.assertEqual(len(calls), 2)
        self.assertEqual(calls[1][-3:], ('--yes', '--account', account))
        self.assertEqual(device.machine_id, 'machine_ef9133cd-0542-42ce-9f89-9ef95e6d7846')

    def test_another_failure_is_not_retried(self):
        failed = base.Result(1, '{"ok":false,"error":{"message":"the server refused the token"}}', '')
        device, calls = self.pair_with(failed)
        self.assertEqual(device.pair('subjec-1', 'pbe_token').code, 1)
        self.assertEqual(len(calls), 1)
