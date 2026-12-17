"""G-52 (pb switch, pb auth, pb setup recovery, pb reset then pb pair): the row's registration, how the smoke checks are
run and judged (receipts, env, the detached auth check), and the stale `pb auth switch` call fixed in the smoke."""
import json
from pathlib import Path
from types import SimpleNamespace
import unittest
from unittest import mock

from e2e.core import config, meta, platforms as P, verdict as V
from e2e.fixtures import smoke_g52
from e2e.suites.golden import g52_workspace_auth as g52


class Result(SimpleNamespace):
    def ok(self):
        return self


class Device:
    """A Unix device whose sh() records each script and env and answers from a queue of (code, output)."""

    def __init__(self, *answers, platform=P.LINUX):
        self.platform, self.is_windows = platform, False
        self.answers, self.calls = list(answers), []

    def sh(self, script, timeout=0, input=None, env=None):
        self.calls.append((script, env))
        code, output = self.answers.pop(0) if self.answers else (0, '')
        return Result(code=code, output=output, stdout=output, stderr='')


def receipt(check, **fields):
    return json.dumps({'check': check, 'status': 'PASS', **fields})


class Registration(unittest.TestCase):
    def test_row_is_registered_with_its_fixtures_and_sabotage(self):
        test = meta.load('G-52')
        self.assertEqual(tuple(test.platforms), tuple(P.HOSTS))
        self.assertEqual(set(test.breaks), {'signed-out', 'no-team'})
        self.assertEqual(len(test.asserts), 6)
        self.assertIn('G-52', meta.IDS)


class SmokeFix(unittest.TestCase):
    def test_workspace_switch_uses_the_top_level_switch_not_auth_switch(self):
        text = (config.DEVICE_SMOKE / 'workspace_lifecycle.py').read_text()
        self.assertIn("invoke(pb, 'switch', 'personal', raw=True)", text)
        self.assertNotIn("'auth', 'switch'", text)


class Checks(unittest.TestCase):
    def test_a_passing_receipt_is_returned_and_the_machine_may_use_its_real_home(self):
        device = Device((0, receipt('workspace-switch', empty_team_isolated=True)))
        found = smoke_g52.check(device, '/w', 'workspace_lifecycle', [], 'workspace-switch', 60, {'PAPERBOAT_SMOKE_TEAM': 't1'})
        self.assertEqual(found['empty_team_isolated'], True)
        _, env = device.calls[0]
        self.assertEqual(env, {'PB_SMOKE_ALLOW_REAL_HOME': '1', 'PAPERBOAT_SMOKE_TEAM': 't1'})

    def test_no_receipt_fails_the_check_with_the_output(self):
        device = Device((1, 'Traceback: team not found'))
        with self.assertRaisesRegex(V.CheckFailed, 'team not found'):
            smoke_g52.check(device, '/w', 'workspace_lifecycle', [], 'workspace-switch', 60)

    def test_a_receipt_for_another_check_fails(self):
        device = Device((0, receipt('something-else')))
        with self.assertRaises(V.CheckFailed):
            smoke_g52.check(device, '/w', 'setup_recovery', ['sigint'], 'setup-recovery-sigint', 60)

    def test_a_phase_that_exits_non_zero_fails(self):
        device = Device((2, 'reset refused'))
        with self.assertRaisesRegex(V.CheckFailed, 'exited 2'):
            smoke_g52.phase(device, '/w', 'reset_lifecycle', ['reset'])


class Background(unittest.TestCase):
    def test_the_approval_link_then_the_end_are_read_from_the_device(self):
        device = Device((0, ''))  # the start: nohup of the check
        job = smoke_g52.Background(device, '/w', 'auth_lifecycle', 'machine-a', {}, 'auth')
        started, env = device.calls[0]
        self.assertIn('nohup', started)
        self.assertIn('auth_lifecycle.py', started)
        self.assertIn('machine-a', started)
        self.assertEqual(env, {'PB_SMOKE_ALLOW_REAL_HOME': '1'})
        device.answers.extend([(0, ''), (0, ''), (0, 'https://approve.example.test/x\n'), (0, '0\n'), (0, 'receipt-text')])
        self.assertEqual(job.approval_link(), '')  # the link is not written yet
        self.assertIsNone(job.ended())  # the check has not ended
        self.assertEqual(job.approval_link(), 'https://approve.example.test/x')
        self.assertEqual(job.ended(), (0, 'receipt-text'))

    def test_the_end_carries_a_failed_exit_code(self):
        device = Device((0, ''), (0, '3\n'), (0, 'boom'))
        job = smoke_g52.Background(device, '/w', 'auth_lifecycle', 'machine-a', {}, 'auth')
        self.assertEqual(job.ended(), (3, 'boom'))


class ResetRecovery(unittest.TestCase):
    def test_both_phases_of_a_windows_reset_share_one_scratch_directory(self):
        device = SimpleNamespace(is_windows=True)
        scratch = smoke_g52.make_scratch(device)
        seen = []
        done = SimpleNamespace(returncode=0, stdout='', stderr='')
        with mock.patch.object(smoke_g52.subprocess, 'run', side_effect=lambda *a, **k: seen.append(k['env']['TMPDIR']) or done), \
                mock.patch.object(smoke_g52.smokerun, 'environment', return_value={}):
            smoke_g52.run_script(device, '', 'reset_lifecycle', ['reset'], None, 5, scratch)
            smoke_g52.run_script(device, '', 'reset_lifecycle', ['pair'], None, 5, scratch)
        smoke_g52.drop_scratch(scratch)
        self.assertEqual(seen, [scratch, scratch])
        self.assertFalse(Path(scratch).exists())

    def cleanup(self, reset, answers):
        device = Device(*answers)
        device.name, device.echo = 'm', lambda text: ['echo', text]
        device.pb = lambda *a, **k: SimpleNamespace(code=0)
        t = SimpleNamespace(log=lambda *_: None, wait_until=lambda probe, *a, **k: probe())
        with mock.patch.object(g52, 'restore_sign_in') as signed:
            g52.recover(t, device, '/w', object(), reset, None)
        return device, signed

    def test_a_reset_that_failed_before_its_pair_gets_the_pair_phase_in_cleanup(self):
        device, signed = self.cleanup({'started': True, 'paired': False}, [(0, '')])
        self.assertIn('reset_lifecycle.py pair', device.calls[0][0])
        signed.assert_called_once()

    def test_no_pair_phase_when_the_row_never_reset_or_already_paired(self):
        for reset in ({'started': False, 'paired': False}, {'started': True, 'paired': True}):
            device, _ = self.cleanup(reset, [])
            self.assertEqual(device.calls, [])


class MacTrust(unittest.TestCase):
    """G-52 macOS #1/#3 (golden 2026-12-17): setup recovery was "not healthy" only because the browser certificate
    waited for approval at the Mac's screen. The row approves it as the person there would, and restores the right."""

    class Device:
        platform, workdir = P.MACOS, '/tmp/w'

        def __init__(self, cleanups=None):
            self.commands, self.files, self.cleanups = [], set(), cleanups

        def path(self, *parts):
            return '/'.join(parts)

        def exists(self, path):
            return path in self.files

        def sh(self, command, timeout=None):
            self.commands.append(command)
            if command.endswith('trust-settings.admin allow') and self.cleanups is not None:
                assert self.cleanups, 'the right was weakened before its restore was registered'
            if 'authorizationdb read' in command:
                self.files.add(command.split('> ')[-1].strip("'"))
            return Result(code=0, output='', stdout='', stderr='')

    def test_the_right_is_allowed_for_the_row_and_restored(self):
        from e2e.suites.golden import common
        cleanups = []
        t = SimpleNamespace(cleanup=lambda fn, what: cleanups.append(fn))
        device = self.Device(cleanups)
        common.allow_trust_without_dialog(t, device)
        self.assertIn('authorizationdb read com.apple.trust-settings.admin', device.commands[0])
        self.assertIn('authorizationdb write com.apple.trust-settings.admin allow', device.commands[1])
        self.assertEqual(len(cleanups), 1, 'the restore is registered before the right is weakened')
        cleanups[0]()
        self.assertIn('authorizationdb write com.apple.trust-settings.admin <', device.commands[2])

    def test_the_row_approves_trust_on_a_mac_before_its_checks_and_restores_after_the_recover(self):
        source = Path(g52.__file__).read_text()
        allow = source.index('common.allow_trust_without_dialog(t, device)')
        self.assertLess(source.index('if device.platform == P.MACOS:'), allow)
        self.assertLess(allow, source.index("device.pb('trust'"))
        # cleanups run last-registered first: the right must still be allowed while the recover cleanup re-pairs
        self.assertLess(allow, source.index('t.cleanup(lambda: recover('))
        self.assertLess(source.index("device.pb('trust'"), source.index("'setup_recovery', ['sigint']"))


if __name__ == '__main__':
    unittest.main()

