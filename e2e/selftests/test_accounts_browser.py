"""The browser and account fixtures must never turn a broken driver into a PASS, leak a driver's answer into the
transcript, or lose an account they could not delete. No device, browser or network is used."""
import contextlib
import io
import json
import types
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

from e2e.core import config, meta, runner, verdict as V
from e2e.core.context import T
from e2e.fixtures import accounts, browser, build, teams
from e2e.tools import console_check


def cell(directory, body=lambda t: None, platform='web', needs=()):
    test = meta.Test('G-02', 'self test', (platform,), ('x',), 60, needs, {'switch': 'x'}, False, __name__, body)
    return T(test, platform, 'selftest', 1, Path(directory) / 'cell')


class FakeRunner:
    """Stands for a BrowserHost: records what it was asked and answers from a script."""
    root = '/home/runner/.pbe2e-golden/x'
    alias = 'linuxpool-0'

    def __init__(self, t, answers=None):
        self.t, self.answers, self.calls, self.keep, self.device = t, answers or {}, [], '', object()
        self.number_value = 0

    def must(self, script, what, input=None, timeout=60):
        self.calls.append(('must', what))
        return ''

    def ssh(self, script, input=None, timeout=60):
        self.calls.append(('ssh', script))
        return self.identity
    identity = (0, json.dumps({'email': 'gp-0123456789@example.test', 'password': 'pw-never-shown-0001',
                               'mailToken': 'mail-token-never-shown-0001', 'stage': 'account'}), '')

    def node(self, script, **kwargs):
        self.calls.append(('node', script, kwargs))
        answer = self.answers[script]
        answer = answer.pop(0) if isinstance(answer, list) else answer
        if isinstance(answer, BaseException):
            raise answer
        return answer


class Verdicts(unittest.TestCase):
    def setUp(self):
        self.directory = tempfile.TemporaryDirectory()
        self.addCleanup(self.directory.cleanup)
        self.t = cell(self.directory.name)
        self.host = browser.BrowserHost.__new__(browser.BrowserHost)
        self.host.t, self.host.alias = self.t, 'linuxpool-0'

    def verdict(self, code, stdout, stderr=''):
        return self.host.verdict('probe', code, stdout, stderr, 1.0)

    def test_result_only_with_exit_0(self):
        self.assertEqual(self.verdict(0, 'noise\nE2E-RESULT {"a": 1}\n'), {'a': 1})
        for code in (1, 2, 10, 11):
            with self.assertRaises((V.SetupError, V.CheckFailed)):
                self.verdict(code, 'E2E-RESULT {"a": 1}\n')

    def test_exit_0_without_a_result_is_never_a_pass(self):
        for stdout in ('', 'done\n', 'E2E-RESULT not json\n', 'E2E-FAIL {"message": "x"}\n'):
            with self.assertRaises(V.SetupError):
                self.verdict(0, stdout)

    def test_a_failed_assertion_is_check_failed_with_the_server_errors(self):
        body = {'message': 'no heading', 'serverErrors': [{'status': 502, 'method': 'GET', 'url': 'https://x/y',
                'reference': 'support_01234567-89ab-cdef-0123-456789abcdef'}], 'pageErrors': []}
        with self.assertRaisesRegex(V.CheckFailed, 'no heading.*502 GET'):
            self.verdict(10, 'E2E-FAIL ' + json.dumps(body))
        self.assertEqual(self.t.support_refs, ['support_01234567-89ab-cdef-0123-456789abcdef'])

    def test_harness_trouble_is_setup_error(self):
        with self.assertRaises(V.SetupError):
            self.verdict(11, 'E2E-SETUP {"message": "the sign-in provider is limiting this runner"}')
        for code in (255, 1, 127):
            with self.assertRaises(V.SetupError):
                self.verdict(code, '', 'ssh: connect to host failed')

    def test_a_killed_driver_is_a_failure_not_a_setup_problem(self):
        with self.assertRaises(V.CheckFailed):
            self.verdict(124, '')

    def test_a_result_never_reaches_the_transcript(self):
        self.verdict(0, 'E2E-RESULT {"status": 201, "json": {"data": {"bootstrap_token": "SECRETVALUE123456"}}}')
        self.t._transcript.flush()
        self.assertNotIn('SECRETVALUE', (self.t.dir / 'transcript.log').read_text())


class Accounts(unittest.TestCase):
    def setUp(self):
        self.directory = tempfile.TemporaryDirectory()
        self.addCleanup(self.directory.cleanup)
        self.t = cell(self.directory.name)
        locks = tempfile.TemporaryDirectory()
        self.addCleanup(locks.cleanup)
        self.store = Path(locks.name) / 'store'
        patcher = mock.patch.multiple(accounts, LOCKS=Path(locks.name), SIGNUP_SPACING=0, SIGNUP_SLOTS=1,
                                      STORE=self.store)
        patcher.start()
        self.addCleanup(patcher.stop)
        known = mock.patch.dict(accounts._EGRESS, {'linuxpool-0': '203.0.113.1', 'az-1': '203.0.113.2'})  # its egress address is already learned
        known.start()
        self.addCleanup(known.stop)

    def signed_up(self, *deletions, identity=None):
        runner = FakeRunner(self.t, {'account_signup': {'email': 'gp-0123456789@example.test', 'account_id': 'user_1'},
                                     'account_delete': list(deletions)})
        if identity is not None:
            runner.identity = identity
        self.with_runner(runner)
        return runner, accounts.create(self.t, 'owner')

    def everything_kept_by_the_cell(self):
        self.t._transcript.flush()
        return ((self.t.dir / 'transcript.log').read_text() + repr(self.t.notes) + repr(self.t.leftovers))

    def test_the_controller_keeps_the_login_privately_until_the_account_is_deleted(self):
        _, account = self.signed_up({'deleted': True})
        path = accounts.kept_login(account.ref)
        self.assertEqual((path.stat().st_mode & 0o777, self.store.stat().st_mode & 0o777), (0o600, 0o700))
        record = json.loads(path.read_text())
        self.assertEqual((record['account_id'], record['identity']['password']), ('user_1', 'pw-never-shown-0001'))
        self.t.log('pw-never-shown-0001 mail-token-never-shown-0001')
        self.t.run_cleanups()
        self.assertFalse(path.exists())
        self.assertNotIn('never-shown', self.everything_kept_by_the_cell())

    def delete_calls(self, runner):
        return [c[2] for c in runner.calls if c[0] == 'node' and c[1] == 'account_delete']

    def test_a_session_the_server_still_accepts_deletes_without_a_sign_in_slot(self):
        _, account = self.signed_up({'deleted': True, 'machines_removed': 1, 'machines_listed': 1})
        with mock.patch.object(accounts, '_acquire', side_effect=AssertionError('no slot needed')):
            self.t.run_cleanups()
        self.assertTrue(account.deleted)

    def test_an_old_session_signs_in_once_under_a_slot_and_the_counts_add_up(self):
        runner, account = self.signed_up({'needs_signin': True, 'machines_removed': 1, 'machines_listed': 2},
                                         {'deleted': True, 'machines_removed': 1, 'machines_listed': 1})
        slots = []
        real = accounts._acquire
        with mock.patch.object(accounts, '_acquire', lambda t, runner, wait=None: slots.append(wait) or real(t, runner, wait)), \
                mock.patch('e2e.core.context.T.pause', side_effect=AssertionError('no pause between tries')):
            self.t.run_cleanups()
        first, second = self.delete_calls(runner)
        self.assertIs(first['args']['signin'], False)
        self.assertNotIn('signin', second['args'])
        self.assertEqual((slots, account.deleted), ([None], True))
        self.assertIn('2/3 machines removed', self.everything_kept_by_the_cell())

    def test_the_second_try_waits_only_a_short_time_for_a_slot_and_never_pauses(self):
        failure = V.SetupError('the sign-in did not finish')
        runner, account = self.signed_up({'needs_signin': True}, failure, {'needs_signin': True}, failure)
        waits = []
        real = accounts._acquire
        with mock.patch.object(accounts, '_acquire', lambda t, runner, wait=None: waits.append(wait) or real(t, runner, wait)), \
                mock.patch('e2e.core.context.T.pause', side_effect=AssertionError('no pause between tries')):
            self.t.run_cleanups()
        self.assertEqual(waits, [None, accounts.RETRY_SLOT_WAIT])
        self.assertLess(accounts.RETRY_SLOT_WAIT, 300)
        self.assertTrue(accounts.kept_login(account.ref).is_file())
        said, = [item for item in self.t.leftovers if 'not deleted' in item]
        self.assertIn(f'python3 -m e2e.tools.delete_account {account.ref}', said)

    def test_a_runner_that_ended_leaves_the_login_and_names_the_retry(self):
        lost = V.SetupError('account_delete: the driver ended with exit 255 and no verdict: channel 0:')
        _, account = self.signed_up(lost, lost)
        self.t.run_cleanups()
        self.assertTrue(accounts.kept_login(account.ref).is_file())
        said, = [item for item in self.t.leftovers if 'not deleted' in item]
        for part in ('user_1', f'python3 -m e2e.tools.delete_account {account.ref}'):
            self.assertIn(part, said)
        self.assertNotIn('never-shown', self.everything_kept_by_the_cell())

    def test_a_login_that_cannot_be_copied_is_said_and_nothing_read_is_logged(self):
        lost = V.SetupError('exit 255')
        for identity in ((255, '', 'ssh: lost'), (0, 'pw-never-shown-0001 is not json', '')):
            with self.subTest(code=identity[0]):
                self.t.leftovers.clear()
                _, account = self.signed_up(lost, lost, identity=identity)
                self.assertIn('account_login_not_kept_owner', self.t.notes)
                self.t.run_cleanups()
                self.assertFalse(accounts.kept_login(account.ref).exists())
                self.assertTrue(any('only the runner can delete it' in item for item in self.t.leftovers))
                self.assertNotIn('never-shown', self.everything_kept_by_the_cell())

    def with_runner(self, runner):
        patcher = mock.patch.object(browser, 'host_for', lambda t: runner)
        patcher.start()
        self.addCleanup(patcher.stop)

    def test_deletion_is_registered_before_the_sign_up_runs(self):
        runner = FakeRunner(self.t, {'account_signup': V.SetupError('rate limited'),
                                     'account_delete': {'deleted': False, 'never_created': True}})
        self.with_runner(runner)
        with self.assertRaises(V.SetupError):
            accounts.create(self.t, 'owner')
        self.t.run_cleanups()
        self.assertIn('account_delete', [call[1] for call in runner.calls if call[0] == 'node'])
        self.assertEqual(self.t.leftovers, [])

    def test_an_account_that_cannot_be_deleted_is_listed_and_its_credentials_kept(self):
        failure = V.CheckFailed('account deletion answered 500')
        runner = FakeRunner(self.t, {'account_signup': {'email': 'gp-abc@example.test', 'account_id': 'user_1'},
                                     'account_delete': [failure, failure]})
        self.with_runner(runner)
        account = accounts.create(self.t, 'owner')
        self.assertEqual(self.t.redact(f'mail {account.email}'), 'mail [redacted-secret]')
        self.t.run_cleanups()
        self.assertEqual(len([item for item in self.t.leftovers if 'user_1' in item and 'not deleted' in item]), 1,
                         self.t.leftovers)
        self.assertTrue(runner.keep)

    def test_enrollment_token_is_a_registered_secret_and_a_refusal_fails(self):
        runner = FakeRunner(self.t, {'account_api': [
            {'status': 201, 'json': {'data': {'bootstrap_token': 'tokvalue-0123456789'}}},
            {'status': 403, 'json': {'error': {'code': 'forbidden'}}}]})
        account = accounts.Account(self.t, runner, 'owner', 'owner-1')
        self.assertEqual(account.enrollment_token(), 'tokvalue-0123456789')
        self.assertNotIn('tokvalue', self.t.redact('the token is tokvalue-0123456789'))
        with self.assertRaisesRegex(V.CheckFailed, '403 forbidden'):
            account.enrollment_token()

    def test_a_second_sign_up_waits_for_the_slot(self):
        host = types.SimpleNamespace(alias='az-1')
        with accounts.signup_slot(self.t, host):
            self.assertIsNone(accounts._try_slot())
        handle = accounts._try_slot()
        self.assertIsNotNone(handle)
        handle.close()
        self.t.run_cleanups()

    def egress_runner(self, alias, answer):
        runner = FakeRunner(self.t)
        runner.alias, runner.ssh = alias, lambda script, input=None, timeout=60: answer
        return runner

    def test_runners_behind_one_address_share_a_bucket_and_others_do_not(self):
        echo = mock.patch.dict('os.environ', {'E2E_EGRESS_ECHO_URL': 'https://echo.example.test'})
        echo.start()
        self.addCleanup(echo.stop)
        accounts._EGRESS.clear()
        pauses = []
        with mock.patch('e2e.core.context.T.pause', lambda t, seconds, why: pauses.append(seconds)), \
                mock.patch.object(accounts, 'SIGNUP_SPACING', 8):
            for alias, answer in (('az-1', (0, '203.0.113.7\n', '')), ('az-2', (0, '203.0.113.7', '')),
                                  ('az-3', (0, '203.0.113.8', '')), ('az-4', (0, '2001:DB8::1', '')),
                                  ('az-5', (0, '2001:db8:0::1', '')), ('az-6', (0, '2001:db8::2', ''))):
                accounts._space_out(self.t, accounts._network(self.t, self.egress_runner(alias, answer)))
        # az-2 shares az-1's address and az-5 is az-4's address spelled differently; the IPv6 neighbour az-6 is another client
        self.assertEqual(len(pauses), 2, pauses)

    def test_the_egress_address_is_learned_once_and_a_missing_one_stops_the_cell(self):
        accounts._EGRESS.clear()
        runner = self.egress_runner('az-9', (0, '203.0.113.9', ''))
        runner.ssh = mock.Mock(return_value=(0, '203.0.113.9', ''))
        with mock.patch.dict('os.environ', {'E2E_EGRESS_ECHO_URL': ''}), \
                mock.patch('e2e.core.config.setting', side_effect=V.SetupError('not configured: set E2E_EGRESS_ECHO_URL')):
            with self.assertRaises(V.SetupError):  # unset: no call, no alias fallback
                accounts._network(self.t, runner)
        runner.ssh.assert_not_called()
        with mock.patch.dict('os.environ', {'E2E_EGRESS_ECHO_URL': 'https://echo.example.test'}):
            self.assertEqual(accounts._network(self.t, runner), '203.0.113.9')
            self.assertEqual(accounts._network(self.t, runner), '203.0.113.9')
            runner.ssh.assert_called_once()
            for alias, answer in (('az-a', (7, '', 'refused')), ('az-b', (0, '<html>blocked</html>', ''))):
                with self.assertRaisesRegex(V.SetupError, alias):
                    accounts._network(self.t, self.egress_runner(alias, answer))

    def test_sign_ups_are_spaced_per_runner_network_not_globally(self):
        pauses = []
        with mock.patch('e2e.core.context.T.pause', lambda t, seconds, why: pauses.append(seconds)), \
                mock.patch.object(accounts, 'SIGNUP_SPACING', 8):
            accounts._space_out(self.t, 'net-a')
            accounts._space_out(self.t, 'net-b')  # another network: starts at once
            self.assertEqual(pauses, [])
            accounts._space_out(self.t, 'net-a')  # the same network again: kept apart
        self.assertEqual(len(pauses), 1)
        self.assertGreater(pauses[0], accounts.SIGNUP_SPACING - 2)
    def lost_mail_cell(self, answers):
        lost = V.SetupError('account_signup: mail_lost: the sign-in page waits for the code')
        runner = FakeRunner(self.t, {'account_signup': [lost if a == 'lost' else a for a in answers],
                                     'account_delete': {'deleted': True}})
        self.with_runner(runner)
        patcher = mock.patch.object(accounts, 'MAIL_COOLDOWN', 0)
        patcher.start()
        self.addCleanup(patcher.stop)
        return runner

    def sign_ups(self, runner):
        return len([c for c in runner.calls if c[0] == 'node' and c[1] == 'account_signup'])

    def test_a_lost_code_mail_gets_one_more_sign_up_with_a_fresh_inbox_and_is_counted(self):
        runner = self.lost_mail_cell(['lost', {'email': 'gp-b@example.test', 'account_id': 'user_2'}])
        self.assertEqual(accounts.create(self.t, 'owner').account_id, 'user_2')
        self.assertEqual(self.sign_ups(runner), 2)
        self.assertIn(('must', 'forget the sign-up whose mail was lost'), runner.calls)
        self.assertIn('mail_retry_owner', self.t.notes)
        self.assertNotIn('mail_lost_owner', self.t.notes)

    def test_two_lost_mails_are_setup_error_never_a_third_try(self):
        runner = self.lost_mail_cell(['lost', 'lost', {'email': 'x@example.test'}])
        with self.assertRaisesRegex(V.SetupError, 'mail_lost'):
            accounts.create(self.t, 'owner')
        self.assertEqual(self.sign_ups(runner), 2)
        self.assertIn('mail_lost_owner', self.t.notes)

    def test_any_other_sign_up_trouble_is_not_retried(self):
        for problem in (V.SetupError('the sign-in provider is limiting this runner'), V.CheckFailed('mail_lost')):
            runner = self.lost_mail_cell([problem])
            with self.assertRaises(type(problem)):
                accounts.create(self.t, 'owner')
            self.assertEqual(self.sign_ups(runner), 1)


class InvitationMail(unittest.TestCase):
    def test_only_one_well_formed_row_is_accepted(self):
        self.assertIsNone(teams.parse_outbox('\n'))
        self.assertEqual(teams.parse_outbox('{"urls": []}\n'), {'urls': []})
        for stdout in ('ERROR: nope', '{"urls": []}\n{"urls": []}', '[1]', '{"urls": "x"}'):
            with self.assertRaises(V.SetupError):
                teams.parse_outbox(stdout)

    def test_an_id_that_could_change_the_query_is_refused(self):
        for bad in ('', "invitation_x' or '1'='1", 'mail_1234567890', None):
            with self.assertRaises(V.CheckFailed):
                teams.recorded_invitation(None, bad)


class ConsoleSkew(unittest.TestCase):
    """A stale, unknown or unreadable served console never gets a browser, so no cell can PASS on it."""

    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.t = cell(directory.name)
        repo = tempfile.TemporaryDirectory()
        self.addCleanup(repo.cleanup)
        self.repo = Path(repo.name)
        self.git('init', '--quiet')
        self.old = self.commit('console/a.ts', '1')
        self.cli_only = self.commit('cli/cmd/pb/main.go', '1')
        self.go_test_only = self.commit('shared/recipe/x_test.go', '1')
        self.wasm_input = self.commit('shared/recipe/x.go', '1')
        self.console_change = self.commit('console/a.ts', '2')
        patcher = mock.patch.object(config, 'REPO', self.repo)
        patcher.start()
        self.addCleanup(patcher.stop)

    def git(self, *arguments):
        done = subprocess.run(['git', '-C', str(self.repo), '-c', 'user.name=t', '-c', 'user.email=t@example.test',
                               *arguments], capture_output=True, text=True, check=True, timeout=30)
        return done.stdout.strip()

    def commit(self, name, text):
        (self.repo / name).parent.mkdir(parents=True, exist_ok=True)
        (self.repo / name).write_text(text)
        self.git('add', '-A')
        self.git('commit', '--quiet', '-m', name)
        return self.git('rev-parse', 'HEAD')

    def check(self, deployed, built, t=None):
        answer = mock.Mock(side_effect=deployed) if isinstance(deployed, BaseException) else (lambda: deployed)
        with mock.patch.object(browser, 'deployed_console_sha', answer), \
                mock.patch.object(build, 'info', lambda: {'commit': built}):
            browser.check_console(t or self.t)

    def other_cell(self, platform, needs):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        return cell(directory.name, platform=platform, needs=needs)

    def test_the_same_a_newer_or_an_equivalent_console_is_fresh_and_noted(self):
        for deployed, built in ((self.old, self.old), (self.console_change, self.old), (self.old, self.go_test_only)):
            self.check(deployed, built)
            self.assertEqual((self.t.notes['console_sha'], self.t.notes['build_sha']), (deployed, built))
            self.assertNotIn('console_skew', self.t.notes)

    def test_an_older_console_whose_inputs_changed_is_setup_fail(self):
        for built in (self.wasm_input, self.console_change):
            with self.assertRaisesRegex(V.SetupError, 'stale console'):
                self.check(self.old, built)
        self.assertEqual(self.t.notes['console_sha'], self.old)

    def test_a_cell_that_needs_the_browser_is_strict_on_every_platform(self):
        with self.assertRaisesRegex(V.SetupError, 'stale console'):
            self.check(self.old, self.console_change, self.other_cell('linux', ('account', 'browser')))

    def test_a_cell_that_only_signs_up_through_the_console_is_just_as_strict(self):
        for deployed, noted, why in ((self.old, self.old, 'stale console'), ('0' * 40, '0' * 40, 'does not have'),
                                     (V.SetupError('cannot read'), 'unknown', 'cannot read')):
            t = self.other_cell('macos', ('account', 'devices:2'))
            with mock.patch.dict('os.environ', {'E2E_CONSOLE_SKEW': ''}), self.assertRaisesRegex(V.SetupError, why):
                self.check(deployed, self.console_change, t)
            self.assertEqual((t.notes['console_sha'], t.notes['build_sha']), (noted, self.console_change))
        fresh = self.other_cell('windows', ('account',))
        self.check(self.console_change, self.console_change, fresh)
        self.assertNotIn('console_skew', fresh.notes)

    def test_a_commit_the_repository_does_not_have_is_setup_fail(self):
        with self.assertRaisesRegex(V.SetupError, 'does not have'):
            self.check('0' * 40, self.old)

    def test_an_unreadable_or_silent_console_is_setup_fail(self):
        def page(body):
            return mock.patch.object(browser.urllib.request, 'urlopen', lambda *a, **k: io.BytesIO(body.encode()))
        with mock.patch.object(config, 'console_origin', lambda: 'https://console.example.test'):
            with page(f'<meta content="sentry-release={self.old},sentry-release={self.old}">'):
                self.assertEqual(browser.deployed_console_sha(), self.old)
            for body in ('<html></html>', f'sentry-release={self.old} sentry-release={self.cli_only}',
                         f'sentry-release={self.old}ab', 'sentry-release=dev'):
                with page(body), self.assertRaises(V.SetupError):
                    browser.deployed_console_sha()
            with mock.patch.object(browser.urllib.request, 'urlopen', side_effect=OSError('down')), \
                    self.assertRaisesRegex(V.SetupError, 'cannot read'):
                browser.deployed_console_sha()

    def test_a_stale_console_stops_the_cell_before_a_runner_is_claimed(self):
        from e2e.fixtures import devices
        with mock.patch.object(browser, 'check_console', side_effect=V.SetupError('stale console')), \
                mock.patch.object(devices, 'acquire') as acquire, self.assertRaises(V.SetupError):
            browser.host_for(self.t)
        acquire.assert_not_called()

    # ---- no row can reach the console without the gate, so none has to say that it does
    def test_a_row_that_declares_nothing_about_a_browser_is_gated_before_a_runner_is_claimed(self):
        from e2e.fixtures import devices
        for platform, needs in (('linux', ()), ('macos', ('account', 'devices:1')), ('windows', ('account',))):
            with self.subTest(platform):
                t = self.other_cell(platform, needs)
                with mock.patch.dict('os.environ', {'E2E_CONSOLE_SKEW': ''}), \
                        mock.patch.object(browser, 'require_fresh_console', side_effect=V.SetupError('stale')), \
                        mock.patch.object(build, 'info', lambda: {'commit': 'a' * 40}), \
                        mock.patch.object(devices, 'acquire') as acquire, self.assertRaisesRegex(V.SetupError, 'stale'):
                    browser.host_for(t)
                acquire.assert_not_called()

    def test_only_host_for_makes_a_browser_that_reaches_the_console(self):
        root = Path(__file__).resolve().parents[1]
        made = {}
        for path in root.rglob('*.py'):
            name = path.relative_to(root).as_posix()
            if not name.startswith('selftests/'):
                count = len(re.findall(r'(?<!class )\bBrowserHost\b', path.read_text()))
                if count:
                    made[name] = count
        # its one use in host_for; the tool that deletes a throwaway account is not a row
        self.assertEqual(made, {'fixtures/browser.py': 1, 'tools/delete_account.py': 1})
        source = (root / 'fixtures' / 'browser.py').read_text()
        host_for = source[source.index('def host_for(t):'):source.index('class BrowserSession:')]
        self.assertLess(host_for.index('check_console(t)'), host_for.index('BrowserHost(t,'))

    def test_the_listed_console_inputs_cover_every_package_the_wasm_programs_import(self):
        root = Path(__file__).resolve().parents[2]
        todo, seen = ['cli/cmd/browserterminal-wasm', 'cli/cmd/environmentvault-wasm'], set()
        while todo:
            directory = todo.pop()
            if directory in seen:
                continue
            seen.add(directory)
            sources = [p for p in (root / directory).glob('*.go') if not p.name.endswith('_test.go')]
            self.assertTrue(sources, directory)
            for source in sources:
                header = source.read_text().split('\nfunc ')[0]
                todo += [f'{module}/{rest}' for module, rest in
                         re.findall(r'"github\.com/pinksaucepasta/paperboat/(\w+)/([\w/.-]+)"', header)]
        covered = lambda d: any(d == i or d.startswith(i + '/') for i in browser.CONSOLE_INPUTS)
        self.assertEqual(sorted(d for d in seen if not covered(d)), [])


class ConsoleCheckTool(unittest.TestCase):
    """e2e/tools/console_check.py: the cells' gate with no cell. Exit 0 only for a verified console."""
    setUp, git, commit = ConsoleSkew.setUp, ConsoleSkew.git, ConsoleSkew.commit

    def run_tool(self, deployed, built):
        answer = mock.Mock(side_effect=deployed) if isinstance(deployed, BaseException) else mock.Mock(
            return_value=deployed)
        said = io.StringIO()
        with mock.patch.object(browser, 'deployed_console_sha', answer), contextlib.redirect_stdout(said):
            code = console_check.main([built])
        return code, said.getvalue().splitlines(), answer

    def test_the_same_a_newer_or_an_equivalent_console_is_verified(self):
        for deployed, built in ((self.old, self.old), (self.console_change, self.old), (self.old, self.go_test_only)):
            code, lines, _ = self.run_tool(deployed, built)
            self.assertEqual((code, lines), (0, [f'build under test: {built}', f'served console:   {deployed}',
                                                 'VERIFIED']))

    def test_a_short_sha_is_compared_as_its_full_commit(self):
        code, lines, _ = self.run_tool(self.old, self.old[:10])
        self.assertEqual((code, lines[0]), (0, f'build under test: {self.old}'))

    def test_a_stale_unknown_or_unreadable_console_exits_nonzero_and_says_why(self):
        for deployed, shown, why in ((self.old, self.old, 'stale console'),
                                     ('0' * 40, '0' * 40, 'does not have'),
                                     (V.SetupError('cannot read the served console'), 'unknown', 'cannot read')):
            with mock.patch.dict('os.environ', {'E2E_CONSOLE_SKEW': ''}):
                code, lines, _ = self.run_tool(deployed, self.console_change)
            self.assertEqual((code, lines[1]), (1, f'served console:   {shown}'))
            self.assertTrue(lines[2].startswith('NOT VERIFIED: '), lines)
            self.assertIn(why, lines[2])

    def test_the_record_switch_of_a_run_does_not_verify_a_stale_console(self):
        with mock.patch.dict('os.environ', {'E2E_CONSOLE_SKEW': 'record'}):
            code, lines, _ = self.run_tool(self.old, self.console_change)
        self.assertEqual(code, 1)
        self.assertIn('NOT VERIFIED: stale console', lines[2])

    def test_it_is_the_gate_of_the_cells_that_decides(self):
        with mock.patch.object(browser, 'require_fresh_console', side_effect=V.SetupError('the gate says no')) as gate:
            code, lines, _ = self.run_tool(self.old, self.old)
        self.assertEqual((code, lines[2]), (1, 'NOT VERIFIED: the gate says no'))
        self.assertEqual(gate.call_args.args[1], self.old)

    def test_a_build_the_repository_does_not_have_is_exit_2_and_the_console_is_not_read(self):
        for named in ('0' * 40, 'main', 'HEAD', '--all', self.old[:6]):
            if named.startswith('-'):
                with self.assertRaises(SystemExit) as stop, contextlib.redirect_stderr(io.StringIO()):
                    console_check.main([named])
                self.assertEqual(stop.exception.code, 2)
                continue
            code, lines, answer = self.run_tool(self.old, named)
            self.assertEqual(code, 2, named)
            self.assertTrue(lines[0].startswith('NOT VERIFIED: '), lines)
            answer.assert_not_called()

    def test_it_also_starts_by_its_path(self):
        script = Path(console_check.__file__)
        with tempfile.TemporaryDirectory() as elsewhere:
            done = subprocess.run([sys.executable, str(script), '--help'], cwd=elsewhere, capture_output=True,
                                  text=True, timeout=30, check=False)
        self.assertEqual(done.returncode, 0, done.stderr[-400:])
        self.assertIn('build_sha', done.stdout)


class ConsoleSkewInTheResult(unittest.TestCase):
    """A run that is not final may go on with an unverified console; its result and report must show it."""

    def records(self, skewed):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        t = cell(directory.name, platform='windows', needs=('account',))
        if skewed:
            t.note('console_skew', 'stale console: it serves 60a160ce1a')
        record = {'id': 'G-33', 'platform': 'windows', 'copy': 1, 'verdict': V.PASS}
        t._write(record)  # the first, provisional one
        written = json.loads((t.dir / 'result.json').read_text())
        runner.write_report(directory.name, [record], 1)
        return written, (Path(directory.name) / 'report.md').read_text(), record

    def test_unverified_is_said_in_result_json_and_in_the_report(self):
        written, report, record = self.records(True)
        self.assertIn('stale console', written['console_unverified'])
        self.assertIn('**CONSOLE UNVERIFIED in 1 cell(s)', report)
        self.assertIn('| G-33 | windows | PASS (console unverified) | 1/1 |', report)
        self.assertIn('- G-33 windows #1: stale console', report)

    def test_a_verified_console_says_nothing(self):
        written, report, record = self.records(False)
        self.assertNotIn('console_unverified', written)
        self.assertNotIn('UNVERIFIED', report.upper().replace('CONSOLE_', ''))
        self.assertIn('| G-33 | windows | PASS | 1/1 |', report)


class ConsoleSkewRecorded(unittest.TestCase):
    def check(self, setting):
        from e2e.fixtures import browser
        t = mock.Mock(notes={})
        t.note = t.notes.__setitem__

        def stale(t, built):
            raise V.SetupError('stale console')
        with mock.patch.object(browser, 'require_fresh_console', stale), \
                mock.patch.object(browser.build, 'info', lambda: {'commit': 'a' * 40}), \
                mock.patch.dict('os.environ', {'E2E_CONSOLE_SKEW': setting}):
            browser.check_console(t)
        return t.notes

    def test_a_cell_runs_on_a_skewed_console_only_when_told_to_and_notes_it(self):
        for setting in ('', '1', 'allow'):
            with self.assertRaises(V.SetupError):
                self.check(setting)
        self.assertIn('stale console', self.check('record')['console_skew'])


if __name__ == '__main__':
    unittest.main()
