"""G-42 (accounts): the row is registered, its step output maps to pass and fail as the smoke scripts define them, the
scripts run on the browser runner with the console under test, and the cleanup deletes only an account whose files remain."""
import inspect
import unittest
from unittest import mock

from e2e.core import meta, platforms as P
from e2e.fixtures import smoke_g42 as S
from e2e.suites.golden import g42_accounts


class FakeHost:
    alias = 'runner-test'
    root = '/home/runner/.pbe2e-golden/cell'

    def __init__(self, code=0):
        self.code, self.calls = code, []

    def ssh(self, script, input=None, timeout=60):
        self.calls.append(script)
        return self.code, '', ''

    def must(self, script, what, input=None, timeout=60):
        self.calls.append(script)
        return ''

    def number(self):
        return 7


class Row(unittest.TestCase):
    def test_the_row_is_registered_for_the_web_with_its_sabotage_switch(self):
        test = meta.load('G-42')
        self.assertIn('G-42', meta.IDS)
        self.assertEqual(tuple(test.platforms), (P.WEB,))
        self.assertEqual(test.needs, ('account', 'browser'))
        self.assertEqual(set(test.breaks), {'signed-out-pages'})

    def test_the_shared_account_and_the_browser_are_claimed_before_the_first_step(self):
        source = inspect.getsource(g42_accounts.run)
        first_step = source.index('t.step(') if 't.step(' in source else source.index('with t.step')
        self.assertLess(source.index('t.account()'), first_step)
        self.assertLess(source.index('browser.host_for(t)'), first_step)

    def test_the_deletion_uses_the_rows_own_account_never_the_shared_one(self):
        source = inspect.getsource(g42_accounts.run)
        self.assertIn("S.own_directory(host, 'delete')", source)
        self.assertNotIn("('delete', account", source)


class PageChecks(unittest.TestCase):
    def test_every_pass_line_and_no_fail_passes(self):
        out = 'PASS  layout\nPASS  vault\nall passed\n'
        self.assertEqual(S.page_failures('check-layout.mjs', 0, out), [])

    def test_a_fail_line_is_a_failure_with_its_text(self):
        out = 'PASS  layout\nFAIL  vault shows no recovery path\n'
        failures = S.page_failures('check-layout.mjs', 1, out)
        self.assertEqual(failures, ['check-layout.mjs: vault shows no recovery path'])

    def test_no_output_or_a_nonzero_exit_with_only_passes_fails(self):
        self.assertTrue(S.page_failures('check-layout.mjs', 0, ''))
        self.assertTrue(S.page_failures('check-layout.mjs', 1, 'PASS  layout\n'))

    def test_an_unexpected_skip_fails_and_the_offline_skip_does_not(self):
        self.assertTrue(S.page_failures('x.mjs', 0, 'PASS  a\nSKIP  reading the answers\n'))
        self.assertEqual(S.page_failures('x.mjs', 0, 'PASS  a\nSKIP  offline machine state\n'), [])


class AccountSteps(unittest.TestCase):
    def test_the_json_step_list_maps_each_step(self):
        out = 'some log\n{"steps":[{"step":"refused","ok":true,"detail":""},{"step":"names it","ok":false,"detail":"x"}]}\n'
        self.assertEqual(S.account_steps(out), [(True, 'refused: '), (False, 'names it: x')])

    def test_a_missing_step_list_is_one_failed_step(self):
        self.assertEqual(S.account_steps('crashed'), [(False, 'no step list printed')])


class Running(unittest.TestCase):
    def test_a_script_runs_in_the_drivers_directory_with_the_console_under_test(self):
        host = FakeHost()
        with mock.patch.object(S.config, 'console_origin', lambda: 'https://console.example.test'):
            S.run(host, 'check-layout.mjs', env={'STATE': '/x/state.json'}, timeout=600)
        command = host.calls[-1]
        self.assertIn('cd /home/runner/.pbe2e-golden/cell/drivers', command)
        self.assertIn('ORIGIN=https://console.example.test', command)
        self.assertIn('STATE=/x/state.json', command)
        self.assertIn('node check-layout.mjs', command)
        self.assertIn('export CHROME=', command)

    def test_cleanup_does_nothing_once_the_account_files_are_gone(self):
        host = FakeHost(code=1)  # test -f: no account.json
        with mock.patch.object(S, 'run') as run:
            S.remove_if_signed_up(host, '/d')
        run.assert_not_called()

    def test_cleanup_deletes_a_leftover_account_and_forgets_its_files(self):
        host = FakeHost(code=0)  # account.json is there
        with mock.patch.object(S, 'run', return_value=(0, 'fresh account deleted', '')) as run:
            S.remove_if_signed_up(host, '/d')
        run.assert_called_once()
        self.assertEqual(run.call_args.args[1:3], ('fresh_account.mjs', ('delete', '/d')))
        self.assertTrue(any('rm -f /d/account.json' in call for call in host.calls))

    def test_cleanup_without_a_saved_session_only_forgets_the_files(self):
        host = FakeHost(code=0)
        host.ssh = lambda script, input=None, timeout=60: (1 if 'state.json' in script else 0, '', '')  # account.json, no state.json
        with mock.patch.object(S, 'run') as run:
            S.remove_if_signed_up(host, '/d')
        run.assert_not_called()

    def test_a_failed_cleanup_names_the_step_that_failed(self):
        host = FakeHost(code=0)
        with mock.patch.object(S, 'run', return_value=(1, '', 'no sign-in code arrived')):
            with self.assertRaisesRegex(RuntimeError, 'could not delete the throwaway account: no sign-in code'):
                S.remove_if_signed_up(host, '/d')


if __name__ == '__main__':
    unittest.main()
