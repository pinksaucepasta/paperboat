"""The browser and account fixtures must never turn a broken driver into a PASS, leak a driver's answer into the
transcript, or lose an account they could not delete. No device, browser or network is used."""
import json
from pathlib import Path
import tempfile
import unittest
from unittest import mock

from e2e.core import meta, verdict as V
from e2e.core.context import T
from e2e.fixtures import accounts, browser, teams


def cell(directory, body=lambda t: None):
    test = meta.Test('G-02', 'self test', ('web',), ('x',), 60, (), {'switch': 'x'}, False, __name__, body)
    return T(test, 'web', 'selftest', 1, Path(directory) / 'cell')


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
        patcher = mock.patch.multiple(accounts, LOCKS=Path(locks.name), SIGNUP_SPACING=0, SIGNUP_SLOTS=1)
        patcher.start()
        self.addCleanup(patcher.stop)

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
        with accounts.signup_slot(self.t):
            self.assertIsNone(accounts._try_slot())
        handle = accounts._try_slot()
        self.assertIsNotNone(handle)
        handle.close()
        self.t.run_cleanups()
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


if __name__ == '__main__':
    unittest.main()
