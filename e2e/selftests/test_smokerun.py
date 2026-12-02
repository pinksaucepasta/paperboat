"""The device-smoke wrapper (fixtures/smokerun.py) used by G-40 and G-44: which files travel, how a receipt is judged, what the
Windows run is given. Not a re-test of the smoke logic. Fake devices, no processes."""
import base64
import io
import json
import tarfile
import unittest
from unittest import mock

from e2e.core import config, verdict as V
from e2e.fixtures import smokerun


class Device:
    def __init__(self, windows=False):
        self.is_windows, self.label, self.workdir, self.calls = windows, 'dev', '/w', []
        self.host = mock.Mock(alias='winpool-1')

    def exe(self):
        return 'C:\\Program Files\\Paperboat\\pb.exe'

    def sh(self, script, timeout=0, input=None):
        self.calls.append((script, input))
        return mock.Mock(code=0, output='', ok=lambda: None)


class Files(unittest.TestCase):
    def test_closure_holds_the_script_and_what_it_imports(self):
        names = smokerun.closure('exec_cancel', 'exec_long', 'exec_lifecycle', 'completion_lifecycle')
        for name in ('exec_cancel', 'exec_long', 'exec_lifecycle', 'completion_lifecycle', 'winhost', 'windows_target',
                     'install_lifecycle', 'pairing_lifecycle'):
            self.assertIn(name, names)
        self.assertLess(len(names), 30)

    def test_a_missing_script_is_a_setup_error(self):
        with self.assertRaises(V.SetupError):
            smokerun.closure('no_such_check')

    def test_stage_copies_the_closure_to_a_unix_machine_and_needs_python3(self):
        device = Device()
        directory = smokerun.stage(device, 'completion_lifecycle')
        self.assertEqual(directory, '/w/smoke')
        script, data = device.calls[0]
        self.assertIn('/w/smoke', script)
        with tarfile.open(fileobj=io.BytesIO(base64.b64decode(data)), mode='r:gz') as archive:
            self.assertEqual(sorted(archive.getnames()), [f'{n}.py' for n in smokerun.closure('completion_lifecycle')])
        self.assertIn('python3', device.calls[1][0])

    def test_a_windows_client_copies_nothing(self):
        device = Device(windows=True)
        self.assertEqual(smokerun.stage(device, 'exec_cancel'), '')
        self.assertEqual(device.calls, [])


class Receipt(unittest.TestCase):
    PASS = json.dumps({'check': 'exec-cancel', 'status': 'PASS', 'phases': ['timeout']})

    def test_a_pass_is_exit_zero_with_the_checks_own_receipt(self):
        self.assertEqual(smokerun.judge(0, f'noise\n{self.PASS}\n', 'exec-cancel')['phases'], ['timeout'])

    def test_everything_else_fails_with_the_output(self):
        other = json.dumps({'check': 'other', 'status': 'PASS'})
        failing = json.dumps({'check': 'exec-cancel', 'status': 'FAIL'})
        for code, output in ((1, self.PASS), (0, 'no receipt'), (0, other), (0, failing), (0, '{not json}')):
            with self.subTest(code=code, output=output), self.assertRaises(V.CheckFailed) as caught:
                smokerun.judge(code, output, 'exec-cancel')
            self.assertIn('exec-cancel did not pass', str(caught.exception))

    def test_command_quotes_the_target_and_keeps_the_checks_failure_files_in_the_workdir(self):
        text = smokerun.command('/w/smoke', 'exec_long', ['a b', '--seconds', 1801])
        self.assertTrue(text.startswith('cd /w/smoke && mkdir -p tmp && TMPDIR="$PWD/tmp"; export TMPDIR; '))
        self.assertIn("python3 exec_long.py 'a b' --seconds 1801;", text)
        self.assertIn('tmp/paperboat-f1-error-*', text)
        self.assertTrue(text.endswith('exit $code'))


class Wiring(unittest.TestCase):
    def test_unix_runs_on_the_device(self):
        device = Device()
        device.sh = mock.Mock(return_value=mock.Mock(code=0, output='{"check": "c", "status": "PASS"}'))
        self.assertEqual(smokerun.run(mock.Mock(), device, '/w/smoke', 'exec_cancel', ['m'], 'c', 99)['status'], 'PASS')
        self.assertEqual(device.sh.call_args.args[0], smokerun.command('/w/smoke', 'exec_cancel', ['m']))
        self.assertEqual(device.sh.call_args.kwargs, {'timeout': 99})

    def test_windows_runs_on_the_controller_with_the_devices_login_and_pb_exe(self):
        device = Device(windows=True)
        done = mock.Mock(returncode=0, stdout='{"check": "c", "status": "PASS"}\n', stderr='')
        with mock.patch('subprocess.run', return_value=done) as run:
            smokerun.run(mock.Mock(), device, '', 'completion_lifecycle', ['m'], 'c', 99)
        arguments, how = run.call_args
        self.assertEqual(arguments[0][1:], [str(config.DEVICE_SMOKE / 'completion_lifecycle.py'), 'm'])
        self.assertEqual(how['cwd'], config.DEVICE_SMOKE)
        self.assertEqual(how['timeout'], 99)
        env = how['env']
        self.assertEqual((env['SMOKE_WINDOWS_SSH'], env['SMOKE_WINDOWS_PASSWORD'], env['PB_SMOKE_WINDOWS_PB']),
                         ('winpool-1', '', 'C:\\Program Files\\Paperboat\\pb.exe'))
        self.assertEqual({env['TMPDIR'], env['TEMP'], env['TMP']}, {env['TMPDIR']})  # one scratch directory for its failure files


if __name__ == '__main__':
    unittest.main()
