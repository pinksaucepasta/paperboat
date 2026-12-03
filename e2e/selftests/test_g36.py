"""G-36 (access): the wrapper around the device-smoke checks, not the checks themselves: how what a smoke script printed
becomes a golden verdict, and what each script is given (names, ssh prefixes, Windows environment). Fake devices."""
import json
import tarfile
import io
import unittest
from types import SimpleNamespace
from unittest import mock

from e2e.core import meta, platforms as P, verdict as V
from e2e.fixtures import smoke_g36 as S
from e2e.suites.golden import g36_access as g36


class Checked:
    """A t whose check() raises as the real one does."""

    def check(self, condition, message):
        if not condition:
            raise V.CheckFailed(message)

    def equal(self, got, want, what):
        self.check(got == want, f'{what}: {got!r} != {want!r}')


class Row(unittest.TestCase):
    def test_registered_for_the_three_hosts_with_two_sabotages(self):
        test = meta.load('G-36')
        self.assertEqual(tuple(test.platforms), tuple(P.HOSTS))
        self.assertEqual(set(test.breaks), {'target-offline', 'owner-logged-out'})
        self.assertIn('devices:4', test.needs)
        self.assertIn('browser', test.needs)
        self.assertEqual(len(test.asserts), 6)

    def test_every_smoke_script_it_wraps_exists_in_the_smoke_directory(self):
        from e2e.core import config
        for script in ('local_access.py', 'private_access.py', 'tunnel_private_access.py', 'tunnel_private_access_windows.py',
                       'policy_cli.py', 'machine_tags.py', 'policy_token.py', 'policy_team.py', 'winhost.py'):
            self.assertTrue((config.DEVICE_SMOKE / script).is_file(), script)


class Reading(unittest.TestCase):
    def test_pass_and_fail_lines_with_a_why_and_secrets_removed(self):
        text = ('PASS C250-schema\nFAIL C244-get: got pbat_abc123XYZ back\nnoise\nRESULT FAIL C244-get\n')
        report = S.Report(text, 1)
        self.assertEqual([(name, ok) for name, ok, _ in report.checks], [('C250-schema', True), ('C244-get', False)])
        self.assertNotIn('pbat_abc123XYZ', report.text)
        self.assertEqual(report.failed(), ['C244-get'])

    def test_a_check_name_with_a_colon_is_found_passed_or_failed(self):
        name = 'no rule: the member is refused'
        report = S.Report(f'PASS {name}\nFAIL simple view: grant exec: denied\n', 1)
        t = Checked()
        report.judge(t, name)
        with self.assertRaisesRegex(V.CheckFailed, 'denied'):
            report.judge(t, 'simple view: grant exec')

    def test_local_access_lines_are_named_by_their_check(self):
        report = S.Report.local_access('PASS local-access:https-port-host:local->peer-1 4.1s  F9-01 title\n'
                                       'FAIL local-access:private-address:local->peer-1 9.0s  F9-02 raw boom\n', 1)
        self.assertEqual([(name, ok) for name, ok, _ in report.checks], [('https-port-host', True), ('private-address', False)])

    def test_judge_passes_a_passed_check_and_fails_a_failed_or_missing_one(self):
        report = S.Report('PASS C246-test\nPASS C246-test-invalid\nFAIL C245-set: no\n', 1)
        t = Checked()
        report.judge(t, 'C246-test')
        report.judge(t, 'C246-test-invalid')
        with self.assertRaisesRegex(V.CheckFailed, 'C245-set.*no'):
            report.judge(t, 'C245-set')
        with self.assertRaisesRegex(V.CheckFailed, 'did not run'):
            report.judge(t, 'C249-restore')

    def test_an_exact_name_wins_over_an_earlier_prefix_match(self):
        report = S.Report('FAIL C246-test-invalid: x\nPASS C246-test\n', 0)
        self.assertEqual(report.find('C246-test')[1], True)

    def test_ended_clean_needs_no_failure_and_the_result_line(self):
        t = Checked()
        S.Report('PASS a\nRESULT PASS\n', 0).judge_all(t)
        with self.assertRaises(V.CheckFailed):
            S.Report('PASS a\nFAIL b: x\nRESULT FAIL b\n', 1).judge_all(t)
        with self.assertRaises(V.CheckFailed):
            S.Report('PASS a\n', 0).judge_all(t)  # killed before its RESULT line
        S.Report('PASS a\nFAIL F18-07 team grant: no env\nRESULT FAIL x\n', 1).judge_all(t, ignore=('F18-07',))

    def test_the_tunnel_receipt_is_the_last_json_object(self):
        found = S.receipt('noise\n' + json.dumps({'check': 'tunnel-private-access', 'help': True, 'errors': [], 'sessions': []}))
        self.assertIs(found['help'], True)
        self.assertEqual(S.receipt('nothing here'), {})


class Running(unittest.TestCase):
    def test_lazy_runs_once_and_a_failed_run_fails_every_later_step(self):
        calls = []
        lazy = S.Lazy(lambda: calls.append(1) or 'report')
        self.assertEqual((lazy.get(), lazy.get()), ('report', 'report'))
        self.assertEqual(len(calls), 1)

        def broken():
            calls.append(2)
            raise V.CheckFailed('script did not run')
        failing = S.Lazy(broken)
        for _ in range(2):
            with self.assertRaisesRegex(V.CheckFailed, 'script did not run'):
                failing.get()
        self.assertEqual(calls.count(2), 1)

    def test_lazy_remembers_any_error_not_only_a_failed_check(self):
        calls = []

        def crashes():
            calls.append(1)
            raise OSError('ssh went away')
        lazy = S.Lazy(crashes)
        with self.assertRaises(OSError):
            lazy.get()
        with self.assertRaisesRegex(V.CheckFailed, 'OSError: ssh went away'):
            lazy.get()
        self.assertEqual(len(calls), 1)

    def test_the_smoke_scripts_read_a_policy_with_comments_and_trailing_commas(self):
        import sys
        from e2e.core import config
        sys.path.insert(0, str(config.DEVICE_SMOKE))
        try:
            import winhost
        finally:
            sys.path.remove(str(config.DEVICE_SMOKE))
        text = '{\n // c "x"\n "a": "http://x, // kept", /* b */ "t": {"k": [1, 2,],},\n}'
        self.assertEqual(winhost.loads_jsonc(text), {'a': 'http://x, // kept', 't': {'k': [1, 2]}})

    def test_the_staged_archive_holds_the_smoke_scripts_and_only_scripts(self):
        names = tarfile.open(fileobj=io.BytesIO(S.archive()), mode='r:gz').getnames()
        for script in ('local_access.py', 'winhost.py', 'policy_team.py', 'tunnel_private_access.py'):
            self.assertIn(script, names)
        self.assertTrue(all(name.endswith(('.py', '.sh')) and '/' not in name for name in names))

    def test_the_windows_environment_names_the_cells_own_device(self):
        device = SimpleNamespace(host=SimpleNamespace(alias='winpool-3'), exe=lambda: 'C:\\pb\\pb.exe')
        environment = S.windows_environment(device)
        self.assertEqual((environment['SMOKE_WINDOWS_SSH'], environment['PB_SMOKE_WINDOWS_PB'], environment['SMOKE_WINDOWS_PASSWORD']),
                         ('winpool-3', 'C:\\pb\\pb.exe', ''))

    def test_the_ssh_prefix_is_the_hosts_own_options_and_alias(self):
        host = SimpleNamespace(argv=lambda command, tty=False: ['ssh', '-o', 'BatchMode=yes', 'linuxpool-4', command])
        self.assertEqual(S.ssh_prefix(SimpleNamespace(host=host)), 'ssh -o BatchMode=yes linuxpool-4')

    def test_from_here_runs_the_script_unchanged_in_the_smoke_directory(self):
        with mock.patch('subprocess.run') as run:
            run.return_value = SimpleNamespace(returncode=3, stdout='out', stderr='err')
            self.assertEqual(S.from_here('policy_token.py', '--allowed', 'a'), (3, 'outerr'))
        argv = run.call_args.args[0]
        self.assertTrue(argv[1].endswith('tools/device-smoke/policy_token.py'))
        self.assertEqual(argv[2:], ['--allowed', 'a'])
        self.assertEqual(str(run.call_args.kwargs['cwd']).split('/')[-1], 'device-smoke')


class Wiring(unittest.TestCase):
    """The row's body up to its checks, on fakes: which machine each script is told about."""

    def test_the_owner_is_windows_or_the_machines_ssh_prefix(self):
        windows = SimpleNamespace(is_windows=True)
        linux = SimpleNamespace(is_windows=False, host=SimpleNamespace(argv=lambda c, tty=False: ['ssh', 'h1', c]))
        self.assertEqual(g36.owner_command(windows), 'windows')
        self.assertEqual(g36.owner_command(linux), 'ssh h1')

    def test_the_lists_name_every_smoke_check_the_row_judges_once(self):
        for items in (g36.LOCAL, g36.POLICY, g36.TAGS, g36.TOKEN, g36.DENY):
            names = [name for name, _ in items]
            self.assertEqual(len(names), len(set(names)))
        self.assertIn('deny wins over the grant: the member is refused', [name for name, _ in g36.DENY])
        self.assertIn('explain names the deny rule', [name for name, _ in g36.DENY])

    def test_every_listed_check_is_printed_by_the_smoke_script_that_owns_it(self):
        from e2e.core import config
        sources = {'policy_cli.py': g36.POLICY, 'machine_tags.py': g36.TAGS, 'policy_token.py': g36.TOKEN,
                   'policy_team.py': g36.DENY}
        for script, items in sources.items():
            text = (config.DEVICE_SMOKE / script).read_text(encoding='utf-8')
            for name, _ in items:
                self.assertIn(name.split(' <machine>')[0].split('<')[0].rstrip(), text, f'{script} does not print {name!r}')
        local = (config.DEVICE_SMOKE / 'local_access.py').read_text(encoding='utf-8')
        for name, _ in g36.LOCAL:
            self.assertIn(f"'{name}'", local)


if __name__ == '__main__':
    unittest.main()
