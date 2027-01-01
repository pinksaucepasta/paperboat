"""G-51 (billing edge cases by wrapping checks/fixture_checks.py): receipt and step-log mapping, what the smoke is given,
that a real subprocess is run and interrupted as asked, claim order and which step fails for which smoke result. The smoke's own
logic is not tested here."""
import contextlib
import os
import stat
import subprocess
import tempfile
import textwrap
import time
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest import mock

from e2e.core import config, meta, platforms as P, verdict as V
from e2e.fixtures import build, smoke_g51 as smoke
from e2e.suites.golden import g51_billing_edges as g51

SMOKE = config.CHECKS


def result(check, ok=True, rows=(), detail='', receipt=True):
    return smoke.Result(check, ok, detail, 5, [smoke.Row(*row) for row in rows], receipt)


def good_rows(check):
    """One passing step per fragment the row looks for in this check, plus an ordinary one."""
    rows = [(True, 'billing', 'an ordinary step', 'x')]
    rows += [(True, 'billing', f'seats 2: {fragment}', 'ok') for c, fragment, _, _ in g51.SEAT_CHANGES if c == check]
    return rows


def all_good():
    return {check: result(check, rows=good_rows(check)) for check, *_ in g51.CHECKS}


class Row(unittest.TestCase):
    def test_registered_on_linux_with_one_host_and_no_account(self):
        test = meta.load('G-51')
        self.assertEqual(tuple(test.platforms), (P.LINUX,))
        self.assertEqual(tuple(test.needs), ('devices:1',))  # every smoke check makes its own accounts
        self.assertEqual(len(test.asserts), 8)
        self.assertEqual(set(test.breaks), {'sandbox-key-missing', 'container-left'})
        self.assertIn('G-51', meta.IDS)
        self.assertLessEqual(test.timeout, 3600)

    def test_every_test_list_row_has_its_smoke_check_and_the_checks_exist(self):
        self.assertEqual(sorted(check for check, _, _ in g51.CHECKS), ['billing-declined-card', 'billing-renewal-failure',
            'billing-sandbox-purchase', 'billing-team-lifecycle', 'billing-topup', 'billing-usage-categories'])
        source = (SMOKE / 'billing_checks.py').read_text()
        for check, _, seconds in g51.CHECKS:
            self.assertIn(f"'{check}': ", source, check)
            self.assertLessEqual(seconds, 3600)

    def test_the_step_names_the_row_requires_are_still_written_by_the_smoke(self):
        """A renamed smoke step must not turn into a silent pass or a permanent failure of this row."""
        sources = {'billing-team-lifecycle': (SMOKE / 'billing_checks.py').read_text() + (SMOKE / 'billing_console.mjs').read_text(),
                   'billing-sandbox-purchase': (SMOKE / 'billing_console.mjs').read_text()}
        for check, fragment, _, _ in g51.SEAT_CHANGES:
            wanted = 'seat note while ${last}' if fragment.startswith('seat note while ') else fragment
            self.assertIn(wanted, sources[check], fragment)
        lifecycle = sources['billing-team-lifecycle']
        self.assertIn("'seat-note', '3', '2', 'cancelling'", lifecycle)
        self.assertIn("'seat-note', '3', '2', 'renewing'", lifecycle)


class Receipts(unittest.TestCase):
    def test_the_last_receipt_line_wins_and_noise_is_ignored(self):
        out = 'ok  billing step | x\n{"not": "a receipt"}\n{"check": "a", "status": "FAIL", "detail": "d", "seconds": 3}\n'
        self.assertEqual(smoke.parse_receipt(out)['status'], 'FAIL')
        self.assertIsNone(smoke.parse_receipt('Traceback (most recent call last):\nboom\n'))

    def test_step_log_lines_are_parsed_with_their_spaces(self):
        rows = smoke.parse_rows('PASS billing seats 2: after a reload | shows 3 seats\nFAIL sandbox a | b | c\nnoise\n')
        self.assertEqual([(r.ok, r.cell, r.step, r.detail) for r in rows],
                         [(True, 'billing', 'seats 2: after a reload', 'shows 3 seats'), (False, 'sandbox', 'a', 'b | c')])

    def test_the_log_comes_from_the_receipt_else_from_the_results_directory(self):
        with tempfile.TemporaryDirectory() as folder:
            logs = Path(folder, 'fixture-checks')
            logs.mkdir()
            old, new = logs / 'x-1.log', logs / 'x-2.log'
            old.write_text('FAIL F old | d\n')
            new.write_text('PASS F new | d\n')
            self.assertEqual(smoke.read_rows(folder, 'x', f'summary; 1/1 steps, log {old}')[0].step, 'old')
            self.assertEqual(smoke.read_rows(folder, 'x', 'a receipt detail cut before its log path')[0].step, 'new')
            self.assertEqual(smoke.read_rows(folder, 'other', ''), [])

    def test_passed_and_missing_judge_by_fragment(self):
        r = result('c', rows=[(True, 'F', 'a: x', ''), (False, 'F', 'b: y', 'bad'), (True, 'F', 'c: y', '')])
        self.assertTrue(smoke.passed(r, 'x'))
        self.assertFalse(smoke.passed(r, 'y', at_least=2))
        self.assertFalse(smoke.passed(r, 'no such step'))
        self.assertEqual(smoke.mark_missing(r, 'x'), '')
        self.assertIn('bad', smoke.mark_missing(r, 'y'))
        self.assertIn('0 step(s)', smoke.mark_missing(r, 'no such step'))

    def test_a_failure_names_the_receipt_reason_and_every_failed_step(self):
        text = result('c', False, [(False, 'billing', 'seat check', 'seats 3'), (True, 'billing', 'fine', '')], 'FAIL: 1/2').failure()
        self.assertIn('seat check', text)
        self.assertIn('FAIL: 1/2', text)
        self.assertNotIn('fine', text)
        self.assertIn('no receipt line', result('c', False, receipt=False).failure())


class Given(unittest.TestCase):
    ENV = {'E2E_STRIPE_SANDBOX_HOST': 'sandbox.example.test', 'E2E_STRIPE_SANDBOX_KEY_FILE': '/keys/sandbox',
           'E2E_CONSOLE_ORIGIN': 'https://console.example.test', 'E2E_API_URL': 'https://api.example.test',
           'SMOKE_PW_CHROMIUM': '/opt/chromium', 'SMOKE_DATABASE_HOST': 'db.example.test'}

    def test_the_smoke_gets_the_cells_host_build_results_and_the_sandbox_names_only(self):
        with mock.patch.dict(os.environ, self.ENV):
            env = smoke.environment('linux-3', '/b/pb-linux-arm64', '/r/smoke', 'g51abc')
        self.assertEqual((env['SMOKE_FIXTURE_HOST'], env['SMOKE_FIXTURE_PB'], env['SMOKE_RESULTS_DIR']),
                         ('linux-3', '/b/pb-linux-arm64', '/r/smoke'))
        self.assertEqual((env['SMOKE_STRIPE_SANDBOX_HOST'], env['SMOKE_STRIPE_SANDBOX_KEY_FILE']), ('sandbox.example.test', '/keys/sandbox'))
        self.assertEqual((env['SMOKE_CONSOLE_ORIGIN'], env['SMOKE_OPERATOR_API'], env['SMOKE_PW_CHROMIUM']),
                         ('https://console.example.test', 'https://api.example.test', '/opt/chromium'))

    def test_the_sabotage_points_the_key_at_a_file_that_does_not_exist(self):
        with mock.patch.dict(os.environ, self.ENV):
            env = smoke.environment('h', 'b', '/r/smoke', 'g51abc', sabotage_key=True)
        self.assertEqual(env['SMOKE_STRIPE_SANDBOX_KEY_FILE'], '/r/smoke/no-such-sandbox-key')
        self.assertFalse(Path(env['SMOKE_STRIPE_SANDBOX_KEY_FILE']).exists())

    def test_an_unconfigured_sandbox_is_a_setup_failure(self):
        with mock.patch.dict(os.environ, {}, clear=False), mock.patch.object(config, 'setting', side_effect=V.SetupError('not configured')):
            with self.assertRaises(V.SetupError):
                smoke.environment('h', 'b', '/r', 'g51abc')

    def test_the_binary_is_the_fixture_hosts_architecture(self):
        device = mock.Mock()
        device.binary_for_host.return_value = Path('/b/pb-linux-arm64')
        self.assertEqual(smoke.fixture_binary(device, '/b/manifest.json'), Path('/b/pb-linux-arm64'))


FAKE = '''\
import json, os, signal, sys, time
from pathlib import Path
check = sys.argv[1]
results = Path(os.environ['SMOKE_RESULTS_DIR']) / 'fixture-checks'
results.mkdir(parents=True, exist_ok=True)
def finish(status, detail, rows):
    log = results / f'{check}-20260101T000000Z.log'
    log.write_text(''.join(f'{ok} billing {step} | d\\n' for ok, step in rows))
    print(json.dumps({'check': check, 'status': status, 'detail': detail + f'; log {log}', 'seconds': 1}), flush=True)
    sys.exit(0 if status == 'PASS' else 1)
if check == 'ok':
    print('host', os.environ['SMOKE_FIXTURE_HOST'], 'pb', os.environ['SMOKE_FIXTURE_PB'])
    finish('PASS', 'all', [('PASS', 'one'), ('PASS', 'two')])
if check == 'bad':
    finish('FAIL', '1/2 steps failed', [('PASS', 'one'), ('FAIL', 'two')])
if check == 'crash':
    raise RuntimeError('no receipt')
if check == 'hang':
    time.sleep(float(os.environ.get('FAKE_SLOW_START', 0)))  # a loaded host starting Python late
    try:
        (results / 'ready').write_text('yes')
        time.sleep(60)
    except KeyboardInterrupt:  # the smoke's ExitStack deletes its accounts here
        (results / 'cleaned').write_text('yes')
        raise
'''


class Subprocess(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.directory, self.results = Path(self.temp.name, 'smoke'), Path(self.temp.name, 'results')
        self.directory.mkdir()
        (self.directory / smoke.SCRIPT).write_text(FAKE)
        self.logged = []
        env = dict(os.environ, SMOKE_FIXTURE_HOST='linux-9', SMOKE_FIXTURE_PB='/b/pb', SMOKE_RESULTS_DIR=str(self.results))
        self.runner = smoke.Runner(self.logged.append, env, self.results, time.monotonic() + 3000, self.directory, parallel=2)

    def test_a_pass_receipt_and_its_steps(self):
        got = self.runner.run('ok', 30)
        self.assertTrue(got.ok)
        self.assertEqual([r.step for r in got.rows], ['one', 'two'])
        self.assertIn('host linux-9 pb /b/pb', self.logged[0])

    def test_a_fail_receipt_is_a_failed_result_with_the_failed_step(self):
        got = self.runner.run('bad', 30)
        self.assertFalse(got.ok)
        self.assertIn('two', got.failure())

    def test_a_crash_without_a_receipt_is_a_failure_that_says_so(self):
        got = self.runner.run('crash', 30)
        self.assertFalse(got.ok)
        self.assertFalse(got.receipt)
        self.assertIn('RuntimeError', got.failure())

    def test_a_timeout_interrupts_the_smoke_so_it_cleans_up_and_is_a_failure(self):
        self.check_timeout_cleanup()

    def test_a_smoke_that_starts_later_than_the_timeout_still_cleans_up(self):
        self.runner.env['FAKE_SLOW_START'] = '6'
        self.check_timeout_cleanup()

    def check_timeout_cleanup(self):
        ready, real = self.results / 'fixture-checks' / 'ready', subprocess.Popen

        class StartedFirst(real):  # the timeout clock starts when the fake's cleanup is armed, however late a loaded host starts it
            def communicate(this, input=None, timeout=None):
                if timeout == 5:
                    deadline = time.monotonic() + 120
                    while not ready.exists() and time.monotonic() < deadline:
                        time.sleep(0.05)
                return super().communicate(input, timeout)

        with mock.patch.object(smoke.subprocess, 'Popen', StartedFirst):
            got = self.runner.run('hang', 5)
        self.assertFalse(got.ok)
        self.assertIn('no receipt within 5 s', got.failure())
        self.assertEqual((self.results / 'fixture-checks' / 'cleaned').read_text(), 'yes')

    def test_after_stop_nothing_new_starts(self):
        self.runner.stop()
        got = self.runner.run('ok', 30)
        self.assertFalse(got.ok)
        self.assertEqual(self.logged, [])


class FakeT:
    def __init__(self, directory, broken=()):
        self.dir, self.sabotage, self.events, self.failed, self.cleanups = Path(directory), set(broken), [], [], []
        self.host_commands, self.containers = [], []

    def device(self, role='target'):
        self.events.append(('device', role))
        host = SimpleNamespace(alias='linux-9', run=self.run_on_host)
        return SimpleNamespace(host=host, label='fixtures-linux-linux-9', binary_for_host=lambda manifest: Path('/b/pb-linux-arm64'))

    def run_on_host(self, command, timeout=0):
        self.host_commands.append(command)
        listed = '\n'.join(self.containers)
        if 'docker create' in command:
            self.containers.append('fx-g51-left')
        return SimpleNamespace(code=0, ok=lambda: SimpleNamespace(stdout=listed if 'ps -a --filter' in command else ''), output='')

    def account(self, *a):
        raise AssertionError('the smoke makes its own accounts: the row must not claim one')

    @contextlib.contextmanager
    def setup(self, what):
        self.events.append(('setup', what))
        yield

    @contextlib.contextmanager
    def step(self, what, independent=False):
        self.events.append(('step', what))
        try:
            yield
        except V.CheckFailed as problem:
            self.failed.append((what, str(problem)))

    def check(self, condition, message):
        if not condition:
            raise V.CheckFailed(message)

    def broken(self, name):
        return name in self.sabotage

    def note(self, *a):
        pass

    def log(self, text):
        pass

    def cleanup(self, action, what):
        self.cleanups.append(what)


class FakeRunner:
    results = {}

    def __init__(self, log, env, results, *a, **k):
        FakeRunner.env = env

    def run(self, check, timeout):
        return FakeRunner.results[check]

    def stop(self):
        pass


class Body(unittest.TestCase):
    def go(self, results, broken=()):
        FakeRunner.results = results
        with tempfile.TemporaryDirectory() as directory, mock.patch.object(smoke, 'Runner', FakeRunner), \
                mock.patch.object(build, 'manifest', return_value=Path('/b/manifest.json')), \
                mock.patch.dict(os.environ, Given.ENV):
            t = FakeT(directory, broken)
            g51.run(t)
        return t

    def test_the_host_is_claimed_before_the_first_step_and_no_account_is(self):
        t = self.go(all_good())
        kinds = [kind for kind, _ in t.events]
        self.assertEqual(t.events[0], ('device', 'fixtures'))
        self.assertLess(kinds.index('device'), kinds.index('step'))
        self.assertEqual(kinds.count('device'), 1)
        self.assertEqual(t.failed, [])

    def test_everything_green_has_a_step_per_check_per_change_and_the_leftover_check(self):
        t = self.go(all_good())
        steps = [what for kind, what in t.events if kind == 'step']
        self.assertEqual(len(steps), len(g51.CHECKS) + len(g51.SEAT_CHANGES) + 1)
        self.assertIn(g51.NAMES['billing-sandbox-purchase'], steps)
        self.assertEqual(FakeRunner.env['SMOKE_FIXTURE_HOST'], 'linux-9')

    def test_a_failed_smoke_check_fails_only_its_own_step(self):
        results = all_good()
        results['billing-topup'] = result('billing-topup', False, [(False, 'topup', 'quantity 0 is refused', 'status 500')], '1/2 steps failed')
        t = self.go(results)
        self.assertEqual([what for what, _ in t.failed], [g51.NAMES['billing-topup']])
        self.assertIn('quantity 0 is refused', t.failed[0][1])

    def test_a_lost_receipt_and_an_empty_step_log_both_fail(self):
        results = all_good()
        results['billing-declined-card'] = result('billing-declined-card', False, receipt=False, detail='Traceback')
        results['billing-sandbox-purchase'] = result('billing-sandbox-purchase', True, [])
        t = self.go(results)
        failed = {what for what, _ in t.failed}
        self.assertIn(g51.NAMES['billing-declined-card'], failed)
        self.assertIn(g51.NAMES['billing-sandbox-purchase'], failed)

    def test_each_of_todays_billing_changes_fails_on_its_own_step_when_its_smoke_step_fails_or_vanishes(self):
        for check, fragment, count, what in g51.SEAT_CHANGES:
            with self.subTest(change=what):
                results = all_good()
                rows = [(ok, c, s, d) for ok, c, s, d in [(r.ok, r.cell, r.step, r.detail) for r in results[check].rows]]
                broken = [(False, c, s, 'wrong') if fragment in s else (ok, c, s, d) for ok, c, s, d in rows]
                results[check] = result(check, True, broken)
                self.assertEqual([w for w, _ in self.go(results).failed], [what])
                results[check] = result(check, True, [row for row in rows if fragment not in row[2]])
                self.assertEqual([w for w, _ in self.go(results).failed], [what])

    def test_l37_failing_does_not_hide_the_other_changes_passing(self):
        results = all_good()
        results['billing-team-lifecycle'] = result('billing-team-lifecycle', False, [
            (False, 'billing', 'keeping the plan keeps the scheduled seat removal: 2 seats from the billing date', 'scheduled_seats=None'),
            (True, 'billing', 'seat-note 3 2 cancelling: seat note while cancelling', ''), (True, 'billing', 'seat-note 3 2 renewing: seat note while renewing', ''),
            (True, 'billing', 'seats 2: right after Remove seats, without a reload', ''), (True, 'billing', 'seats 2: after a reload', '')],
            'FAIL')
        failed = [what for what, _ in self.go(results).failed]
        self.assertEqual(sorted(w[:5] for w in failed), sorted([g51.NAMES['billing-team-lifecycle'][:5], 'a sea']))

    def test_a_container_left_on_the_host_fails_the_leftover_step(self):
        t = self.go(all_good(), broken=('container-left',))
        self.assertEqual([w for w, _ in t.failed], ['nothing is left on the fixture host'])
        self.assertIn('fx-g51-left', t.failed[0][1])
        self.assertEqual(self.go(all_good()).failed, [])

    def test_the_sandbox_key_sabotage_reaches_the_smoke(self):
        self.go(all_good(), broken=('sandbox-key-missing',))
        self.assertTrue(FakeRunner.env['SMOKE_STRIPE_SANDBOX_KEY_FILE'].endswith('no-such-sandbox-key'))

    def test_cleanups_run_last_registered_first_so_the_checks_are_interrupted_before_the_host_is_cleared(self):
        t = self.go(all_good())
        self.assertEqual([c.split()[0] for c in t.cleanups], ['delete', 'remove', 'wait', 'interrupt'])  # delete: the accounts a killed check left, last of all


if __name__ == '__main__':
    unittest.main()


class ScopeTest(unittest.TestCase):
    def test_container_filter_is_this_cells_only(self):
        import re as r
        pattern = r.search(r'name=(\S+)', smoke.clear('g51abc'))[1]
        self.assertTrue(r.search(pattern, 'fx-solo-g51abc101112-ab12'))
        self.assertTrue(r.search(pattern, 'fx-left-g51abc'))
        self.assertFalse(r.search(pattern, 'fx-solo-101112-ab12'))
        self.assertFalse(r.search(pattern, 'fx-solo-g51fff101112-ab12'))

    def test_no_check_starts_past_the_deadline(self):
        runner = smoke.Runner(print, {}, '/nonexistent', time.monotonic() + 30)
        result = runner.run('billing-topup', 3300)
        self.assertFalse(result.ok)
        self.assertIn('time ran out', result.detail)


class LeftAccounts(unittest.TestCase):
    def test_a_killed_checks_account_is_deleted_with_the_smokes_browser_settings(self):
        """The delete needs ORIGIN and PW_CHROMIUM, or it leaves the account behind."""
        with tempfile.TemporaryDirectory() as directory:
            state = Path(directory) / 'tmp' / 'fx-decl-x-1' / 'state.json'
            state.parent.mkdir(parents=True)
            state.write_text('{}')
            seen = []
            done = SimpleNamespace(returncode=0)
            with mock.patch.object(smoke.subprocess, 'run', side_effect=lambda argv, **k: seen.append((argv, k['env'])) or done), \
                    mock.patch.object(config, 'setting', return_value='~/chrome'):
                smoke.delete_accounts(directory, env={'SMOKE_CONSOLE_ORIGIN': 'https://console.example.test',
                                                      'SMOKE_PW_CHROMIUM': '/x/remote_chrome.sh', 'SMOKE_BROWSER_HOST': 'h'})
            (argv, env), = seen
            self.assertEqual(argv[1:3], ['fresh_account.mjs', 'delete'])
            self.assertEqual((env['ORIGIN'], env['PW_CHROMIUM'], env['SMOKE_BROWSER_HOST'], env['STATE']),
                             ('https://console.example.test', '/x/remote_chrome.sh', 'h', str(state)))

    def test_nothing_left_runs_nothing(self):
        with tempfile.TemporaryDirectory() as directory, mock.patch.object(smoke.subprocess, 'run') as run:
            smoke.delete_accounts(directory)
        run.assert_not_called()
