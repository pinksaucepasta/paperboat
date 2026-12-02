"""G-37 (sessions and managed SSH): the wrapper around the device-smoke checks — result mapping, how the scripts are run
and what they are given — with fake devices. The smoke logic itself is not re-tested here."""
import json
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest import mock

from e2e.core import meta, platforms as P, verdict as V
from e2e.fixtures import smoke_wrap as wrap
from e2e.suites.golden import g37_sessions_ssh as g37

PASS = json.dumps({'check': 'ssh-forwarding', 'status': 'PASS', 'machine_ids': [], 'detail':
                   'domain=x RESULT ok:[ ' + ' '.join(g37.FORWARDING) + ' ] fail:[ ]'})


class Checker:
    def check(self, condition, message):
        if not condition:
            raise V.CheckFailed(message)

    def equal(self, got, want, what):
        self.check(got == want, f'{what}: {got!r} != {want!r}')

    def broken(self, name):
        return False


class Row(unittest.TestCase):
    def test_registered_on_linux_with_a_browser_for_the_team(self):
        test = meta.load('G-37')
        self.assertEqual(tuple(test.platforms), (P.LINUX,))
        self.assertIn('browser', test.needs)
        self.assertEqual(set(test.breaks), {'target-offline', 'build-missing'})
        self.assertEqual(len(test.asserts), 7)

    def test_every_wrapped_script_exists(self):
        for name in ('session_lifecycle.py', 'session_sharing_lifecycle.py', 'ssh_doctor_lifecycle.py', 'ssh_forwarding.sh',
                     'ssh_refusals.sh', 'ssh_live_revoke.sh', 'ssh_other_user.sh', 'test-systemd.Dockerfile', 'stage_fixtures.py',
                     *wrap.SHELL_FILES):
            self.assertTrue((wrap.config.DEVICE_SMOKE / name).is_file(), name)


class Result(unittest.TestCase):
    def test_receipt_is_the_last_json_line_with_a_check_and_status(self):
        self.assertEqual(wrap.receipt('noise\n{"x": 1}\n' + PASS + '\n')['check'], 'ssh-forwarding')
        self.assertIsNone(wrap.receipt('{"x": 1}\nnot json'))
        self.assertIsNone(wrap.receipt(''))

    def test_listed_parts(self):
        ok, fail = wrap.listed('domain=d RESULT ok:[ a b ] fail:[ c(Permission denied) ]')
        self.assertEqual((ok, fail), (['a', 'b'], 'c(Permission denied)'))
        self.assertEqual(wrap.listed('CASE x [pb: y]'), ([], ''))

    def test_judge_passes_a_complete_receipt(self):
        wrap.judge(Checker(), wrap.receipt(PASS), PASS, g37.FORWARDING)

    def test_judge_refuses_a_failed_receipt_a_missing_part_and_no_receipt(self):
        failed = {'check': 'c', 'status': 'FAIL', 'detail': 'RESULT ok:[ ] fail:[ a(x) ]'}
        with self.assertRaisesRegex(V.CheckFailed, 'FAIL'):
            wrap.judge(Checker(), failed, '')
        short = {'check': 'c', 'status': 'PASS', 'detail': 'RESULT ok:[ port-forward-plain ] fail:[ ]'}
        with self.assertRaisesRegex(V.CheckFailed, 'agent-forward-plain'):
            wrap.judge(Checker(), short, '', g37.FORWARDING)
        with self.assertRaisesRegex(V.CheckFailed, 'no result'):
            wrap.judge(Checker(), None, 'boom')


class Wiring(unittest.TestCase):
    def test_shell_check_runs_a_private_copy_with_the_cleanup_replaced(self):
        seen = {}

        def fake_run(argv, **kwargs):
            script = Path(argv[1])
            seen['argv'] = argv[2:]
            seen['files'] = sorted(path.name for path in script.parent.iterdir())
            seen['cleanup'] = (script.parent / 'cleanup_test_account.py').read_text()
            seen['original'] = script.read_bytes() == (wrap.config.DEVICE_SMOKE / script.name).read_bytes()
            return SimpleNamespace(returncode=0, stdout=PASS + '\n', stderr='')

        with mock.patch.object(wrap.subprocess, 'run', fake_run):
            found, _ = wrap.run_shell('ssh_live_revoke.sh', 'host-1', '/build/pb', extra=('cli',))
        self.assertEqual(found['status'], 'PASS')
        self.assertEqual(seen['argv'], ['host-1', '/build/pb', 'cli'])
        self.assertEqual(seen['files'], ['cleanup_test_account.py', 'ct_env.sh', 'ssh_live_revoke.sh', 'stage_binary.sh'])
        self.assertTrue(seen['original'])
        self.assertIn('SystemExit(0)', seen['cleanup'])

    def test_python_check_runs_in_the_staged_tree_with_the_real_home_allowed(self):
        calls = []
        device = SimpleNamespace(sh=lambda command, timeout: calls.append(command) or SimpleNamespace(stdout=PASS, output=PASS))
        found, _ = wrap.run_python(device, '/tmp/tree', 'session_lifecycle.py', ['target-1', '--check', 'manage'])
        self.assertEqual(found['check'], 'ssh-forwarding')
        self.assertEqual(calls, ["cd /tmp/tree && PB_SMOKE_ALLOW_REAL_HOME=1 python3 session_lifecycle.py target-1 --check manage"])

    def test_the_image_is_built_only_when_missing(self):
        commands = []
        host = SimpleNamespace(run=lambda command, **kw: commands.append((command, kw['input'])) or SimpleNamespace(ok=lambda: None))
        wrap.ensure_image(None, host)
        command, dockerfile = commands[0]
        self.assertIn('image inspect test-systemd', command)
        self.assertIn('|| sudo -n docker build', command)
        self.assertIn(b'systemd', dockerfile)

    def test_the_build_comes_from_the_manifest_directory_and_the_sabotage_names_a_missing_file(self):
        client = SimpleNamespace(BINARIES={'Linux x86_64': 'pb-linux-amd64'},
                                 sh=lambda *a, **k: SimpleNamespace(ok=lambda: SimpleNamespace(stdout='Linux x86_64\n')))
        with mock.patch.object(g37.build, 'manifest', lambda: Path('/runs/1/manifest.json')):
            self.assertEqual(g37.local_binary(Checker(), client), Path('/runs/1/pb-linux-amd64'))
        broken = Checker()
        broken.broken = lambda name: name == 'build-missing'
        self.assertEqual(g37.local_binary(broken, client), g37.MISSING_BUILD)
        client.sh = lambda *a, **k: SimpleNamespace(ok=lambda: SimpleNamespace(stdout='Linux riscv64\n'))
        with mock.patch.object(g37.build, 'manifest', lambda: Path('/runs/1/manifest.json')):
            with self.assertRaises(V.SetupError):
                g37.local_binary(Checker(), client)


if __name__ == '__main__':
    unittest.main()
