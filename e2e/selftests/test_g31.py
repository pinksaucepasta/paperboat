"""G-31 (a recording from a machine tab plays like /recordings/<id>; the team smoke recordings_lifecycle.py run on the
controller): the wrapper's receipt mapping, its argv and environment, the controller client's approval-link parsing and
the row's registration. The smoke logic itself is not re-tested here."""
import io
import json
import os
import subprocess
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest import mock

from e2e.core import config, meta, platforms as P, verdict as V
from e2e.fixtures import controller_pb, recordings_smoke as rs
from e2e.suites.golden import g31_recording as g31

ALL_MANUAL = {'status': 'PASS', 'check': 'recordings', 'phases': ['manual_start_stop', 'rec_in_connect', 'cli_list',
                                                                  'cli_export', 'cli_play']}


class FakeT:
    def __init__(self):
        self.logged = []

    def log(self, text):
        self.logged.append(text)


class Row(unittest.TestCase):
    def test_registered_for_the_web_with_the_team_need_and_its_break(self):
        test = meta.load('G-31')
        self.assertEqual(tuple(test.platforms), (P.WEB,))
        self.assertIn('team', test.needs)
        self.assertIn('G-31', meta.IDS)
        self.assertEqual(set(test.breaks), {'replay-unavailable'})
        self.assertEqual(test.timeout, 1800)  # the split keeps it under 30 min

    def test_every_smoke_phase_has_a_step_and_its_receipt_names(self):
        self.assertEqual([phase for phase, _ in g31.SMOKE_PHASES], ['manual', 'exec', 'second', 'rule', 'long'])
        self.assertEqual(set(rs.PHASES), {'manual', 'exec', 'second', 'rule', 'long'})


class Receipt(unittest.TestCase):
    def test_the_last_json_line_with_a_status_is_the_receipt(self):
        output = 'noise\n{"armed": true}\n' + 'x' * 3 + '\n' + '{"check": "recordings", "status": "PASS", "phases": []}\n'
        self.assertEqual(rs.receipt_of(output)['check'], 'recordings')

    def test_no_receipt_when_the_smoke_printed_none_or_only_broken_json(self):
        self.assertIsNone(rs.receipt_of('Traceback (most recent call last):\nRuntimeError: boom\n'))
        self.assertIsNone(rs.receipt_of('{"status": "PASS"\n'))  # truncated JSON is not a receipt

    def test_a_passing_phase_returns_its_receipt(self):
        receipt = rs.judge('manual', 0, '{"check": "recordings", "status": "PASS", "phases": ["manual_start_stop", '
                                        '"rec_in_connect", "cli_list", "cli_export", "cli_play"]}\n')
        self.assertEqual(receipt['status'], 'PASS')

    def test_a_non_zero_exit_fails_even_with_a_pass_receipt(self):
        with self.assertRaisesRegex(V.CheckFailed, 'exited 1'):
            rs.judge('manual', 1, '{"check": "recordings", "status": "PASS", "phases": []}\n')

    def test_a_crash_fails_with_its_exit_and_its_last_output(self):
        with self.assertRaisesRegex(V.CheckFailed, '(?s)exited 1.*the rule did not start the recording'):
            rs.judge('rule', 1, 'Traceback\nRuntimeError: the rule did not start the recording\n')

    def test_a_clean_exit_without_a_receipt_fails(self):
        with self.assertRaisesRegex(V.CheckFailed, 'printed no receipt'):
            rs.judge('rule', 0, 'the smoke ended early\n')

    def test_a_fail_status_fails_even_with_exit_zero(self):
        with self.assertRaisesRegex(V.CheckFailed, "status 'FAIL'"):
            rs.judge('second', 0, '{"check": "recordings", "status": "FAIL", "phases": ["rec_on_attach"]}\n')

    def test_a_phase_missing_from_the_receipt_fails(self):
        without_play = dict(ALL_MANUAL, phases=[p for p in ALL_MANUAL['phases'] if p != 'cli_play'])
        with self.assertRaisesRegex(V.CheckFailed, 'did not report cli_play'):
            rs.judge('manual', 0, json.dumps(without_play) + '\n')

    def test_a_long_phase_needs_its_export_phase(self):
        with self.assertRaisesRegex(V.CheckFailed, 'did not report cli_export_long'):
            rs.judge('long', 0, '{"status": "PASS", "phases": ["cli_export"]}\n')


class Wiring(unittest.TestCase):
    def test_argv_runs_the_smoke_script_for_one_phase_with_the_team_and_the_vault(self):
        argv = rs.command('rule', 'team-x', 'mach-1', Path('/tmp/vault'))
        self.assertEqual(argv[1], str(config.DEVICE_SMOKE / 'recordings_lifecycle.py'))
        self.assertEqual(argv[2:], ['mach-1', '--team', 'team-x', '--only', 'rule', '--vault-password-file', '/tmp/vault'])

    def test_no_vault_flag_without_a_vault(self):
        self.assertNotIn('--vault-password-file', rs.command('second', 'team-x', 'mach-1', None))

    def test_run_phase_runs_under_the_clients_home_from_the_device_smoke_folder(self):
        client = SimpleNamespace(env=lambda: {'HOME': '/tmp/g31-home', 'PATH': os.environ.get('PATH', '')})
        done = subprocess.CompletedProcess([], 0, stdout='{"status": "PASS", "phases": ["rec_on_attach"]}\n', stderr='')
        with mock.patch.object(rs.subprocess, 'run', return_value=done) as run:
            receipt = rs.run_phase(FakeT(), client, 'second', 'team-x', 'mach-1', Path('/tmp/vault'))
        self.assertEqual(receipt['status'], 'PASS')
        kwargs = run.call_args.kwargs
        self.assertEqual(kwargs['env'], {'HOME': '/tmp/g31-home', 'PATH': os.environ.get('PATH', '')})
        self.assertEqual(kwargs['cwd'], config.DEVICE_SMOKE)
        self.assertIs(kwargs['stdin'], subprocess.DEVNULL)
        self.assertEqual(run.call_args.args[0][-1], '/tmp/vault')

    def test_run_phase_turns_a_hang_into_a_failed_step(self):
        client = SimpleNamespace(env=lambda: {'HOME': '/tmp/g31-home'})
        with mock.patch.object(rs.subprocess, 'run', side_effect=subprocess.TimeoutExpired('x', 1)):
            with self.assertRaisesRegex(V.CheckFailed, 'did not finish'):
                rs.run_phase(FakeT(), client, 'long', 'team-x', 'mach-1', None)

    def test_run_phase_fails_the_step_when_the_smoke_exits_non_zero(self):
        client = SimpleNamespace(env=lambda: {'HOME': '/tmp/g31-home'})
        done = subprocess.CompletedProcess([], 2, stdout='', stderr='RuntimeError: no unlocked vault\n')
        with mock.patch.object(rs.subprocess, 'run', return_value=done):
            with self.assertRaisesRegex(V.CheckFailed, 'exited 2'):
                rs.run_phase(FakeT(), client, 'manual', 'team-x', 'mach-1', None)


class Client(unittest.TestCase):
    def test_binaries_by_controller_arch_and_no_other_arch(self):
        self.assertEqual(controller_pb.binary_name('x86_64'), 'pb-linux-amd64')
        self.assertEqual(controller_pb.binary_name('aarch64'), 'pb-linux-arm64')
        with self.assertRaisesRegex(V.SetupError, 'no Linux binary'):
            controller_pb.binary_name('riscv64')

    def test_env_keeps_the_process_environment_and_moves_home(self):
        client = controller_pb.Client.__new__(controller_pb.Client)
        client.home, client.binary = Path('/tmp/g31-home'), Path('/tmp/g31-home/bin/pb')
        env = client.env()
        self.assertEqual(env['HOME'], '/tmp/g31-home')
        self.assertEqual(env['PAPERBOAT_SMOKE_PB'], '/tmp/g31-home/bin/pb')  # the checks run the build, not a system pb
        self.assertEqual(env['PATH'], os.environ.get('PATH', ''))

    def test_env_has_no_session_bus_so_pb_never_asks_the_controllers_keyring(self):
        client = controller_pb.Client.__new__(controller_pb.Client)
        client.home, client.binary = Path('/tmp/g31-home'), Path('/tmp/g31-home/bin/pb')
        with mock.patch.dict(os.environ, {'DBUS_SESSION_BUS_ADDRESS': 'unix:path=/run/user/1/bus'}):
            self.assertNotIn('DBUS_SESSION_BUS_ADDRESS', client.env())

    def test_a_login_that_exits_without_a_link_says_how_and_shows_only_its_error_fields(self):
        client = controller_pb.Client.__new__(controller_pb.Client)
        client.t = SimpleNamespace(secret=lambda value: value)
        process = SimpleNamespace(stdout=iter(['{"ok":false,"error":{"code":"operation_failed","category":"local_io"}}\n',
                                               'token-abc\n']), poll=lambda: 1)
        with self.assertRaises(V.SetupError) as raised:
            client._approval_url(process)
        self.assertIn('exit 1', str(raised.exception))
        self.assertIn('code=operation_failed category=local_io', str(raised.exception))
        self.assertNotIn('token-abc', str(raised.exception))

    def test_a_login_that_fails_after_the_approval_names_pbs_error_fields(self):
        class Process:
            stdout = io.StringIO('{"ok":true,"data":{"approval_url":"https://example.test/a?x=1"}}\n'
                                 '{"ok":false,"error":{"code":"operation_failed","category":"local_io","message":"m"}}\n')

            def wait(self, timeout):
                return 1

            def poll(self):
                return 1
        client = controller_pb.Client.__new__(controller_pb.Client)
        client.t = SimpleNamespace(secret=lambda value: value)
        client.account = SimpleNamespace(approve_cli_login=lambda url: None)
        client.binary, client.home = Path('/nonexistent/pb'), Path('/tmp/x')
        with mock.patch.object(controller_pb.subprocess, 'Popen', lambda *a, **k: Process()):
            with self.assertRaises(V.CheckFailed) as raised:
                client.sign_in()
        self.assertIn('exit 1', str(raised.exception))
        self.assertIn('code=operation_failed category=local_io', str(raised.exception))
        self.assertNotIn('example.test', str(raised.exception))

    def test_approval_link_is_registered_as_a_secret_and_returned(self):
        client = controller_pb.Client.__new__(controller_pb.Client)
        client.t = SimpleNamespace(secret=lambda value: value)
        lines = ['{"status": "waiting",\n', '"approval_url": "https://example.test/cli/approve?x=1"}\n']
        process = SimpleNamespace(stdout=io.StringIO(''.join(lines)))
        self.assertEqual(client._approval_url(process), 'https://example.test/cli/approve?x=1')

    def test_no_approval_link_is_a_setup_failure_and_the_output_is_not_shown(self):
        client = controller_pb.Client.__new__(controller_pb.Client)
        client.t = SimpleNamespace(secret=lambda value: value)
        process = SimpleNamespace(stdout=io.StringIO('{"error": "token-abc"}\n'), poll=lambda: 1)
        with self.assertRaises(V.SetupError) as caught:
            client._approval_url(process)
        self.assertNotIn('token-abc', str(caught.exception))


if __name__ == '__main__':
    unittest.main()
