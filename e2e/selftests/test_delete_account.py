"""The retry of a throwaway account deletion from the controller's kept login: only the harness's own sign-ups, one at a
time, nothing of the login printed, the copy gone only when the account is."""
import contextlib
import io
import json
from pathlib import Path
import tempfile
import unittest
from unittest import mock

from e2e.core import verdict as V
from e2e.fixtures import accounts, browser, devices
from e2e.selftests.test_accounts_browser import FakeRunner
from e2e.tools import delete_account as tool

LOGIN = {'email': 'gp-0123456789@example.test', 'password': 'pw-never-shown-0001',
         'mailToken': 'mail-token-never-shown-0001', 'stage': 'account'}


class Retry(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.root = Path(directory.name)
        patcher = mock.patch.multiple(accounts, LOCKS=self.root / 'locks', SIGNUP_SPACING=0, SIGNUP_SLOTS=1,
                                      STORE=self.root / 'store')
        patcher.start()
        self.addCleanup(patcher.stop)
        accounts.STORE.mkdir()
        self.placed, self.claimed = [], []

    def keep(self, ref, **identity):
        accounts.kept_login(ref).write_text(json.dumps(
            {'account_id': 'user_1', 'role': 'owner', 'identity': dict(LOGIN, **identity)}))

    def run_tool(self, *refs, answers=()):
        outer, answers = self, list(answers)

        class Runner(FakeRunner):
            def __init__(self, t, device):
                super().__init__(t, {'account_delete': answers})

            def prepare(self):
                pass

            def must(self, script, what, input=None, timeout=60):
                outer.placed.append((script, input))
                return ''
        printed = io.StringIO()
        with mock.patch.object(browser, 'BrowserHost', Runner), contextlib.redirect_stdout(printed), \
                mock.patch.object(devices, 'acquire', lambda t, role, platform: self.claimed.append(role)), \
                mock.patch('e2e.core.context.T.pause', lambda *a: None):
            code = tool.main([*refs, '--run-dir', str(self.root / 'runs')])
        everything = printed.getvalue() + ''.join(
            path.read_text() for path in (self.root / 'runs').rglob('*') if path.is_file())
        self.assertNotIn('never-shown', everything)
        return code, printed.getvalue()

    def test_a_deleted_account_loses_its_copy_and_the_login_went_over_stdin(self):
        self.keep('owner-0a1b2c3d')
        code, said = self.run_tool('owner-0a1b2c3d', answers=[{'deleted': True}])
        self.assertEqual((code, said), (0, 'owner-0a1b2c3d user_1: deleted\n'))
        self.assertFalse(accounts.kept_login('owner-0a1b2c3d').exists())
        script, sent = self.placed[-1]
        self.assertIn('pw-never-shown-0001', sent)
        self.assertNotIn('never-shown', script)

    def test_a_failure_keeps_the_copy_exits_1_and_the_next_one_still_runs(self):
        self.keep('owner-0a1b2c3d')
        self.keep('member-0a1b2c3d')
        failure = V.CheckFailed('account deletion answered 500')
        code, said = self.run_tool('owner-0a1b2c3d', 'member-0a1b2c3d', answers=[failure, failure])
        self.assertEqual(code, 1)
        self.assertIn('owner-0a1b2c3d user_1: NOT deleted', said)
        self.assertTrue(accounts.kept_login('owner-0a1b2c3d').is_file())
        self.assertEqual(len(self.claimed), 2)

    def test_only_a_throwaway_sign_up_of_the_harness_is_taken(self):
        for email in ('someone@example.com', 'gp-xyz@example.test', 'test-0001-a@example.test', ''):
            self.keep('owner-0a1b2c3d', email=email)
            code, said = self.run_tool('owner-0a1b2c3d')
            self.assertEqual(code, 1)
            self.assertIn('refused', said)
        for ref in ('../../x', 'missing-00000000'):
            self.assertEqual(self.run_tool(ref)[0], 1)
        self.assertEqual((self.claimed, self.placed), ([], []))


if __name__ == '__main__':
    unittest.main()
