"""Every "the service is back" claim proves hostd itself. The macOS fixture is what discovery's G-25 copy 2 collected
after its update (build 723bf998, evidence/machine-*.service.log): pb service status all green, hostd without a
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

GENERATION = 'd81044c5a6324ec1b9b80764697ecfe1'
HOSTD = f'com.pinksaucepasta.paperboat.hostd.u501.{GENERATION}'
SERVICE_STATUS = ('{"schema_version":"1.0","ok":true,"data":{"host_services_running":true,"service":"paperboatd",'
                  '"status":"running"}}')
EVIDENCE = f'''58926\t0\tcom.pinksaucepasta.paperboatd
56245\t0\tcom.pinksaucepasta.paperboat.session-owner.u501.{GENERATION}
-\t0\tcom.pinksaucepasta.paperboat.update-activate.u501
58580\t0\tcom.pinksaucepasta.paperboat.carrier.u501.{GENERATION}
58748\t0\tio.paperboat.machineguard
58627\t0\tcom.pinksaucepasta.paperboat.runtime-privileged.u501
58643\t0\tcom.pinksaucepasta.paperboat.updated.u501
-\t0\t{HOSTD}
'''


def mac(listing):
    device = macos.MacDevice.__new__(macos.MacDevice)
    device.label = 'the Mac'
    device.sh = lambda script, **_: base.Result(0, 'uid=501\n' + listing, '', 0.0, script)
    device.pb = lambda *args, **_: base.Result(0, SERVICE_STATUS, '', 0.0, 'pb ' + ' '.join(args))
    return device


def of(kind, stdout):
    device = kind.__new__(kind)
    device.label = 'the machine'
    device.sh = lambda script, **_: base.Result(0, stdout, '', 0.0, script)
    return device


class States:
    """A device whose hostd is, one read after another, the given processes (the last one stays)."""
    label = 'the machine'

    def __init__(self, *pids):
        self.pids, self.reads = list(pids), 0

    def hostd_state(self):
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
        device = mac(EVIDENCE)
        self.assertIn('"status":"running"', device.pb('service', 'status', '--json').stdout)
        self.assertEqual(device.hostd_state()['pid'], 0)
        with self.assertRaisesRegex(V.CheckFailed, 'hostd is not running.*pid=- '):
            lifecycle.hostd_up(self.t, device, timeout=0)
        once = lambda t, d, what='', timeout=0, real=lifecycle.hostd_up: real(t, d, what, 0)
        with mock.patch.object(lifecycle, 'hostd_up', once):
            with self.assertRaisesRegex(V.CheckFailed, 'hostd is not running'):
                lifecycle.service_running(self.t, device)

    def test_a_removed_job_is_not_running_whatever_else_runs(self):
        device = mac(EVIDENCE.replace(f'-\t0\t{HOSTD}\n', ''))
        state = device.hostd_state()
        self.assertEqual(state['pid'], 0)
        self.assertIn('no com.pinksaucepasta.paperboat.hostd job of user 501', state['detail'])

    def test_only_this_users_hostd_with_a_pid_counts(self):
        other = f'777\t0\tcom.pinksaucepasta.paperboat.hostd.u5012.{GENERATION}\n'
        self.assertEqual(mac(EVIDENCE + other).hostd_state()['pid'], 0)
        live = mac(EVIDENCE.replace(f'-\t0\t{HOSTD}', f'612\t0\t{HOSTD}'))
        self.assertEqual(lifecycle.hostd_up(self.t, live, timeout=0)['pid'], 612)


class Stays(Case):
    def test_a_relaunched_process_is_a_crash_loop_not_running(self):
        with self.assertRaisesRegex(V.CheckFailed, 'did not stay up for 12 s: pid=10 then pid=11'):
            lifecycle.hostd_up(self.t, States(10, 11), timeout=0)
        with self.assertRaisesRegex(V.CheckFailed, 'did not stay up'):
            lifecycle.hostd_up(self.t, States(10, 0), timeout=0)

    def test_one_restart_then_steady_passes(self):
        with mock.patch('time.sleep'):
            self.assertEqual(lifecycle.hostd_up(self.t, States(10, 11, 11, 11), timeout=30)['pid'], 11)

    def test_it_waits_longer_than_the_relaunch_delays(self):
        self.assertGreater(lifecycle.HOSTD_STAYS, 10)


class Platforms(unittest.TestCase):
    def test_systemd(self):
        unit = f'paperboat-hostd-u1001-{GENERATION}.service'
        live = of(linux.LinuxDevice, f'uid=1001\nMainPID=812 Id={unit} ActiveState=active SubState=running \n')
        self.assertEqual(live.hostd_state()['pid'], 812)
        looping = of(linux.LinuxDevice, f'uid=1001\nMainPID=0 Id={unit} ActiveState=activating SubState=auto-restart \n')
        self.assertEqual(looping.hostd_state()['pid'], 0)
        self.assertIn('activating/auto-restart', looping.hostd_state()['detail'])
        gone = of(linux.LinuxDevice, 'uid=1001\n')
        self.assertEqual(gone.hostd_state(), {'pid': 0, 'detail': 'no paperboat-hostd unit is loaded'})

    def test_the_linux_script_asks_systemd_for_this_users_hostd_units(self):
        with tempfile.TemporaryDirectory() as directory:
            fake = Path(directory) / 'systemctl'
            fake.write_text('#!/bin/sh\nif [ "$1" = list-units ]; then echo "$*" >&2; '
                            'echo "paperboat-hostd-u7-a.service loaded active running x"; '
                            'else printf "MainPID=5\\nId=%s\\nActiveState=active\\nSubState=running\\n" "$2"; fi\n')
            fake.chmod(0o755)
            done = subprocess.run(['sh', '-c', linux.LinuxDevice.HOSTD], capture_output=True, text=True, check=True,
                                  env={'PATH': f'{directory}:/usr/bin:/bin'}, timeout=30)
        self.assertRegex(done.stderr, r'paperboat-hostd-u\d+-\*\.service')
        self.assertEqual(of(linux.LinuxDevice, done.stdout).hostd_state()['pid'], 5)

    def test_windows_judges_the_hostd_service_alone(self):
        def device(*rows):
            return of(windows.WindowsDevice, ''.join(row + '\n' for row in rows))
        others = ['PaperboatLocalDaemon-u1|Running|40|Auto', 'PaperboatCarrier-u1-a|Running|41|Auto']
        self.assertEqual(device(*others, 'PaperboatHostd-u1-a|Running|42|Auto').hostd_state()['pid'], 42)
        stopped = device(*others, 'PaperboatHostd-u1-a|Stopped|0|Auto').hostd_state()
        self.assertEqual(stopped['pid'], 0)
        self.assertIn('Stopped', stopped['detail'])
        self.assertEqual(device(*others).hostd_state(), {'pid': 0, 'detail': 'there is no PaperboatHostd service'})

    def test_the_container_script_finds_only_the_hostd_child(self):
        with tempfile.TemporaryDirectory() as directory:
            for pid, argv in {'7': ['pb', 'daemon', '--foreground'], '21': ['/usr/local/bin/pb', 'daemon', '__runtime-hostd'],
                              '30': ['pb', 'daemon', '__runtime-worker', '--socket', 's'],
                              '44': ['sh', '-c', 'echo daemon __runtime-hostd ']}.items():
                (Path(directory) / pid).mkdir()
                (Path(directory) / pid / 'cmdline').write_bytes(b''.join(word.encode() + b'\0' for word in argv))
            script = container.ContainerDevice.HOSTD.replace('/proc/', directory + '/')
            done = subprocess.run(['sh', '-c', script], capture_output=True, text=True, check=True, timeout=30)
        self.assertEqual(done.stdout.split(), ['21'])
        self.assertEqual(of(container.ContainerDevice, done.stdout).hostd_state()['pid'], 21)
        self.assertEqual(of(container.ContainerDevice, '').hostd_state()['pid'], 0)


class Rows(unittest.TestCase):
    def test_every_row_that_says_the_service_is_back_proves_hostd(self):
        for module in (g07_docker, g08_pair, g09_presence, g25_update, g26_uninstall, g27_doctor):
            self.assertIn('lifecycle.hostd_up(', inspect.getsource(module), module.__name__)
        for module in (g04_install_linux, g05_install_macos, g06_install_windows):
            self.assertIn('lifecycle.service_running(', inspect.getsource(module), module.__name__)
        self.assertIn('hostd_up(', inspect.getsource(lifecycle.service_running))


if __name__ == '__main__':
    unittest.main()
