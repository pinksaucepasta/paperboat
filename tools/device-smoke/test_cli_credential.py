import json
import subprocess
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

import cli_credential
import free_plan

HERE = Path(__file__).resolve().parent


def done(code=0, out='', err=''):
    return subprocess.CompletedProcess([], code, out, err)


class PbBackedCredential(unittest.TestCase):
    """The CLI's token files live in the daemon's root-owned state directory and their layout is pb's; the checks ask pb (G-48 linux
    2026-12-17: 'no CLI access secret file under /home/runner/.config/paperboat')."""

    def setUp(self):
        patch.object(cli_credential, '_token', None).start()
        self.addCleanup(patch.stopall)

    def test_the_token_is_made_once_by_pb_and_its_revoke_is_registered_for_the_end_of_the_process(self):
        calls = []
        registered = []

        def pb(*args):
            calls.append(args)
            return done(0, json.dumps({'data': {'secret': 'pbat_SECRET'}}))

        with patch.object(cli_credential, '_pb', pb), patch.object(cli_credential.atexit, 'register', lambda *a: registered.append(a)):
            self.assertEqual('pbat_SECRET', cli_credential.access_token())
            self.assertEqual('pbat_SECRET', cli_credential.access_token())
        self.assertEqual(1, len(calls))
        name = calls[0][2]
        self.assertEqual(('api-token', 'create', name, '--workspace', 'personal', '--expires', '1d', '--json'), calls[0])
        self.assertEqual([(pb, 'api-token', 'revoke', name, '--workspace', 'personal', '--yes')], registered)

    def test_a_failed_create_says_how_to_sign_in_and_registers_nothing(self):
        with patch.object(cli_credential, '_pb', lambda *a: done(1, '', 'not signed in')), \
                patch.object(cli_credential.atexit, 'register', side_effect=AssertionError('a revoke for a token never made')):
            with self.assertRaisesRegex(RuntimeError, 'pb login'):
                cli_credential.access_token()

    def test_the_server_comes_from_pb_config_show(self):
        with patch.object(cli_credential, '_pb', lambda *a: done(0, json.dumps({'data': {'server_url': 'https://api.example.test'}}))):
            self.assertEqual('https://api.example.test', cli_credential.server_url())

    def test_no_smoke_script_reads_the_keychain_or_a_home_credential_file(self):
        for name in ('cli_credential.py', 'bugreport_lifecycle.py', 'config_sync_lifecycle.py', 'free_plan.py', 'net_blip.py', 'usage_categories.py'):
            text = (HERE / name).read_text()
            for old in ('find-generic-password', 'keychain_tokens', '.config/paperboat'):
                self.assertNotIn(old, text, name)


class StateBase(unittest.TestCase):
    def test_the_system_base_is_the_default_and_user_mode_has_its_own(self):
        with patch.dict(cli_credential.os.environ, {'PAPERBOAT_USER_MODE': ''}), patch.object(cli_credential, 'DARWIN', False):
            self.assertEqual(Path('/var/lib/paperboat'), cli_credential.state_base())
        with patch.dict(cli_credential.os.environ, {'PAPERBOAT_USER_MODE': '1', 'XDG_STATE_HOME': '/x/state'}), \
                patch.object(cli_credential.os, 'getuid', return_value=1000):
            self.assertEqual(Path('/x/state/paperboat'), cli_credential.state_base())


class DiagnosticsText(unittest.TestCase):
    """free_plan counted plan-gate events in ~/.local/state/paperboat, which no machine writes to any more: it counted 0 and passed."""

    def test_the_events_under_the_state_directory_are_read(self):
        with tempfile.TemporaryDirectory() as base:
            events = Path(base, 'user/runtime/daemon/diagnostics')
            events.mkdir(parents=True)
            (events / 'e.ndjson').write_text('{"code": "subscription_required"}\n')
            with patch.object(cli_credential, 'state_base', return_value=Path(base)), patch.object(free_plan.os, 'getuid', return_value=0):
                self.assertIn('subscription_required', free_plan.diagnostics_text())

    def test_a_directory_that_cannot_be_read_fails_instead_of_counting_nothing(self):
        with tempfile.TemporaryDirectory() as base, patch.object(cli_credential, 'state_base', return_value=Path(base)), \
                patch.object(free_plan.os, 'getuid', return_value=0):
            with self.assertRaisesRegex(RuntimeError, 'cannot read the daemon diagnostics'):
                free_plan.diagnostics_text()


class BugreportReadsTheStateDirectory(unittest.TestCase):
    """bugreport_lifecycle gathered secrets from ~/.config/paperboat and diagnostics from ~/.local/state/paperboat, which hold nothing now."""

    def test_the_paths_are_the_daemons_state_directory(self):
        import bugreport_lifecycle
        base = cli_credential.state_base()
        self.assertEqual((base / 'user/config', base / 'user/runtime', base / 'user/runtime/daemon'),
                         (bugreport_lifecycle.CONFIG, bugreport_lifecycle.RUNTIME, bugreport_lifecycle.STATE))

    def test_no_credential_file_fails_instead_of_checking_nothing(self):
        import bugreport_lifecycle
        with tempfile.TemporaryDirectory() as empty, patch.object(bugreport_lifecycle, 'CONFIG', Path(empty)):
            with self.assertRaisesRegex(RuntimeError, 'no CLI credential could be read'):
                bugreport_lifecycle.secret_files()


if __name__ == '__main__':
    unittest.main()
