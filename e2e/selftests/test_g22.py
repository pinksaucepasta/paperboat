"""G-22 wrappers: the console GitHub check's output mapping and command, the lifecycle's check names, and the row's needs."""
import shlex
import unittest

from e2e.core import config, meta, platforms as P, verdict as V
from e2e.fixtures import smoke_g22


class GitHubOutput(unittest.TestCase):
    def test_each_pass_and_fail_line_is_one_check_with_its_detail(self):
        output = ('PASS  the new account has no GitHub connection\n'
                  'FAIL  /github/callback refuses a forged code and state  (no answer)\n'
                  'PASS  GitHub accepts the app and the redirect address (it asks the person to sign in)  (HTTP 302)\n')
        self.assertEqual(smoke_g22.github_checks(1, output), [
            (True, 'the new account has no GitHub connection', ''),
            (False, '/github/callback refuses a forged code and state', 'no answer'),
            (True, 'GitHub accepts the app and the redirect address (it asks the person to sign in)', 'HTTP 302')])

    def test_other_lines_are_not_checks(self):
        output = 'Error: browserType.launch failed\nPASSWORD  leaked?\n'
        with self.assertRaises(V.SetupError):
            smoke_g22.github_checks(1, output)

    def test_an_exit_other_than_its_own_verdict_is_the_harness_failing(self):
        with self.assertRaises(V.SetupError):
            smoke_g22.github_checks(2, 'PASS  the new account has no GitHub connection\n')

    def test_no_lines_is_the_smoke_not_running_to_its_end(self):
        with self.assertRaises(V.SetupError):
            smoke_g22.github_checks(0, '')

    def test_the_command_passes_origin_state_and_the_pinned_playwright(self):
        command = smoke_g22.github_command('/r', 'https://console.example.test', '/r/s/state.json')
        self.assertIn('cd /r/drivers', command)
        self.assertIn('ORIGIN=https://console.example.test', command)
        self.assertIn('STATE=/r/s/state.json', command)
        self.assertIn('playwright/index.mjs', command)
        self.assertIn('node console_github.mjs', command)

    def test_a_path_with_a_space_is_quoted(self):
        command = smoke_g22.github_command('/r dir', 'https://console.example.test', '/r dir/state.json')
        self.assertIn(shlex.quote('/r dir/state.json'), command)


class LifecycleChecks(unittest.TestCase):
    def test_every_named_check_is_still_in_the_smoke_file(self):
        text = config.DEVICE_SMOKE.joinpath('config_sync_lifecycle.py').read_text()
        for name in smoke_g22.LIFECYCLE_CHECKS:
            self.assertIn(f"'{name}'", text, name)

    def test_the_twelve_checks_are_distinct(self):
        self.assertEqual(len(smoke_g22.LIFECYCLE_CHECKS), 12)
        self.assertEqual(len(set(smoke_g22.LIFECYCLE_CHECKS)), 12)


class Row(unittest.TestCase):
    def test_declared_on_every_host_with_the_browser_and_team_it_uses(self):
        test = meta.load('G-22')
        self.assertEqual(tuple(test.platforms), tuple(P.HOSTS))
        self.assertEqual(set(test.needs), {'account', 'devices:1', 'browser', 'team'})
        self.assertGreaterEqual(test.timeout, smoke_g22.LIFECYCLE_SECONDS + smoke_g22.GITHUB_SECONDS)
        self.assertLessEqual(test.timeout, 3600)
        self.assertEqual(set(test.breaks), {'worker-stopped'})
        self.assertIn('G-22', meta.IDS)

    def test_no_stale_worker_unit_names_in_the_row_or_the_lifecycle(self):
        from e2e.suites.golden import g22_config_sync as row
        import inspect
        for source in (inspect.getsource(row), config.DEVICE_SMOKE.joinpath('config_sync_lifecycle.py').read_text()):
            self.assertNotIn('runtime-config', source)
            self.assertNotIn('PaperboatRuntimeConfig', source)

    def test_pause_and_resume_are_the_whole_daemon(self):
        from unittest import mock
        from e2e.suites.golden import g22_config_sync as row, lifecycle
        machine = mock.Mock()
        t = mock.Mock()
        with mock.patch.object(lifecycle, 'host_up', lambda *args, **kwargs: {'pid': 1}):
            row.pause_sync(t, machine)
            row.resume_sync(t, machine)
        machine.daemon_stop.assert_called_once_with()
        machine.daemon_start.assert_called_once_with()

    def test_the_lifecycle_is_the_last_thing_the_row_does(self):
        import inspect
        from e2e.suites.golden import g22_config_sync as row
        source = inspect.getsource(row.run)
        self.assertLess(source.index("'console GitHub connect check runs to its end'"),
                        source.index("'config sync lifecycle smoke runs to its end'"))
