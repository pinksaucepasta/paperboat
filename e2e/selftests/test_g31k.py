"""G-31 team extension (wrapping tools/device-smoke): how the two smoke receipts become golden verdicts, the settings the
wrapper needs (refused when missing, never a skip), the console-start adapter, the claim order, and the member vault
command. The smoke scripts' own logic is theirs to test: nothing of it is repeated here."""
import json
import os
import unittest
import unittest.mock
from types import SimpleNamespace

from e2e.core import config, meta, platforms as P, verdict as V
from e2e.fixtures import smoke_g31k as S
from e2e.suites.golden import g31_recording as g31
from e2e.suites.golden import g57_bucket_planloss as g57


class Ticket:
    """The parts of the cell's T a wrapper touches."""

    def __init__(self):
        self.cleanups, self.secrets, self.failures = [], [], []
        self.tag = 'abc123'

    def check(self, condition, message):
        if not condition:
            self.failures.append(message)
            raise V.CheckFailed(message)
        return condition

    def cleanup(self, action, what):
        self.cleanups.append((what, action))

    def secret(self, value):
        self.secrets.append(value)
        return value

    def redact(self, text):
        for value in self.secrets:
            text = text.replace(value, '<secret>')
        return text

    def unique(self, prefix='gp'):
        return f'{prefix}-abc-12'


class Device:
    """sh() records its script and answers with a scripted result; pb() is a plain result."""

    def __init__(self, label='box', code=0):
        self.label, self.workdir, self.code = label, '/work/w', code
        self.scripts, self.inputs = [], []
        self.host = SimpleNamespace(argv=lambda command: ['ssh', '-o', 'BatchMode=yes', 'box.example.test', command])

    def sh(self, script, timeout=60, input=None, env=None):
        self.scripts.append(script)
        self.inputs.append(input)
        return SimpleNamespace(code=self.code, stdout='/home/u', stderr='', ok=lambda: self)


def receipt(**fields):
    return json.dumps({'check': 'recording-key-rotation', **fields})


class Mapping(unittest.TestCase):
    def test_a_pass_receipt_with_passing_steps_is_a_pass(self):
        out = 'noise\n' + receipt(status='PASS', steps=[{'step': 'replace', 'status': 'PASS'}])
        run = S.Run(0, out)
        self.assertEqual(S.expect(Ticket(), run, 'key', check='recording-key-rotation')['status'], 'PASS')

    def test_a_FAIL_step_fails_the_step_even_at_exit_zero(self):
        out = receipt(status='FAIL', steps=[{'step': 'reset', 'status': 'FAIL', 'error': 'reset did not make generation 3'}])
        with self.assertRaises(V.CheckFailed) as caught:
            S.expect(Ticket(), S.Run(0, out), 'key', check='recording-key-rotation')
        self.assertIn('reset did not make generation 3', str(caught.exception))

    def test_a_nonzero_exit_fails_even_with_a_pass_receipt(self):
        with self.assertRaises(V.CheckFailed):
            S.expect(Ticket(), S.Run(1, receipt(status='PASS', steps=[])), 'key', check='recording-key-rotation')

    def test_a_missing_receipt_is_a_fail_not_a_pass(self):
        with self.assertRaises(V.CheckFailed):
            S.expect(Ticket(), S.Run(0, 'PASS but no JSON'), 'bucket', check='team-bucket')

    def test_only_the_named_check_counts(self):
        out = json.dumps({'check': 'team-bucket', 'status': 'PASS', 'phases': []})
        self.assertIsNone(S.Run(0, out).receipt('recording-key-rotation'))
        self.assertEqual(S.Run(0, out).receipt('team-bucket')['phases'], [])


class Wiring(unittest.TestCase):
    def test_the_store_settings_are_required_and_named(self):
        unset = unittest.mock.Mock(smoke_value=lambda name: '')  # whatever this host's smoke settings and environment hold
        with unittest.mock.patch.dict(os.environ), unittest.mock.patch.object(config, '_targets', return_value=unset):
            os.environ.pop('E2E_S3_FIXTURE_HOST', None)
            with self.assertRaisesRegex(V.SetupError, 'E2E_S3_FIXTURE_HOST'):
                S.s3_fixture.settings()

    def test_the_member_command_reaches_the_member_by_ssh(self):
        member = Device('member')
        self.assertEqual(S.ssh_prefix(member), "ssh -o BatchMode=yes box.example.test")

    def test_the_row_is_web_only_and_needs_the_team_and_two_machines(self):
        test = meta.load('G-31')
        self.assertEqual(tuple(test.platforms), (P.WEB,))
        self.assertIn('team', test.needs)
        self.assertIn('devices:2', test.needs)
        self.assertIn('G-31', meta.IDS)

    def test_the_key_rotation_runs_first_on_the_still_keyless_team_and_bucket_and_plan_loss_are_g57s(self):
        with open(g31.__file__) as handle:
            names = [line.split("'")[1] for line in handle.read().splitlines() if "t.step('" in line]
        self.assertTrue(names[1].startswith('team recording key'), names)
        self.assertFalse([n for n in names if n.startswith(('team bucket', 'plan loss'))], names)
        with open(g57.__file__) as handle:
            text = handle.read()
        names = [line.split("'")[1] for line in text.splitlines() if "t.step('" in line]
        self.assertEqual([n.split(':')[0] for n in names], ['team bucket', 'plan loss (last)'])  # it ends the plan
        first = text.index('t.setup(') if 't.setup(' in text else text.index('t.step(')
        self.assertTrue(all(text.index(claim) < first for claim in ('t.account(', 't.machine(', 't.browser(')))
        self.assertLess(text.index('first_key('), text.index("t.step('team bucket"))  # the bucket records: needs the key

    def test_g57_is_its_own_web_row_bounded_at_45_minutes(self):
        test = meta.load('G-57')
        self.assertIn('G-57', meta.IDS)
        self.assertEqual(tuple(test.platforms), (P.WEB,))
        self.assertIn('team', test.needs)
        self.assertEqual(test.timeout, 2700)  # worst case about 38 min plus margin
        self.assertEqual(set(test.breaks), {'cancel-not-sent'})


class Bridge(unittest.TestCase):
    """The console start: a request the smoke leaves is answered by the browser driver, success 0, failure 1 with the reason."""

    def setUp(self):
        import tempfile
        self.directory = tempfile.mkdtemp()
        self.addCleanup(__import__('shutil').rmtree, self.directory, True)

    def request(self):
        import os
        os.environ['BRIDGE_DIR'] = self.directory
        self.addCleanup(os.environ.pop, 'BRIDGE_DIR', None)
        from e2e.core import config
        import importlib.util
        spec = importlib.util.spec_from_file_location('bridge', config.DEVICE_SMOKE / 'console_start_bridge.py')
        module = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(module)
        module.put('r1.req', {'team': 'team-x', 'session': 'sess-1'})
        return S._bridge('claim', bridge_dir=self.directory).strip()

    def test_a_start_the_browser_does_is_answered_zero_with_the_session_it_was_asked_for(self):
        line = json.loads(self.request())
        calls = []
        session = SimpleNamespace(run=lambda script, args, timeout: calls.append((script, args)))
        self.assertEqual(S.answer_start(Ticket(), session, dict(line, id='0' * 32), self.directory, 'pw'), 0)
        self.assertEqual(calls, [('g31_record_start', {'session': 'sess-1', 'vaultPassword': 'pw'})])
        self.assertEqual(json.load(open(f"{self.directory}/{'0' * 32}.res"))['code'], 0)

    def test_a_refused_start_is_answered_one_with_the_reason_and_never_the_password(self):
        def refuse(script, args, timeout):
            raise V.CheckFailed('the console refused: pw-secret needs a vault')
        t = Ticket()
        t.secret('pw-secret')
        line = json.loads(self.request())
        self.assertEqual(S.answer_start(t, SimpleNamespace(run=refuse), dict(line, id='1' * 32), self.directory, 'pw-secret'), 1)
        answer = json.load(open(f"{self.directory}/{'1' * 32}.res"))
        self.assertEqual(answer['code'], 1)
        self.assertNotIn('pw-secret', answer['message'])
        self.assertIn('needs a vault', answer['message'])


class Fixtures(unittest.TestCase):
    def test_the_member_vault_is_initialised_then_unlocked_on_the_member(self):
        member, t = Device('member'), Ticket()
        S.member_vault(t, member, 'pw-value')
        script = member.scripts[-1]
        self.assertIn('env init', script)
        self.assertIn('env unlock --password-stdin', script)
        self.assertNotIn('pw-value', script)
        self.assertIn('pw-value', member.inputs[0])  # written to the 0600 file on the member  # the password travels in a file, never in the command


if __name__ == '__main__':
    unittest.main()


class FirstKey(unittest.TestCase):
    """G-57 setup: the first console recording must report key generation 1, else the setup fails (never a pass)."""

    def outcome(self, code, receipt):
        run = S.Run(code, json.dumps(receipt))
        with unittest.mock.patch.object(S, 'run_local', return_value=run) as local:
            result = S.first_key(Ticket(), None, None, 'pw', SimpleNamespace(id='gpteam-abc-12'),
                                 SimpleNamespace(machine_id='m1'), '/tmp/v')
        self.assertTrue(str(local.call_args[0][4]).endswith('first_recording_key.py'))
        return result

    def test_generation_one_passes(self):
        self.assertEqual(self.outcome(0, {'check': 'first-recording-key', 'status': 'PASS', 'generation': 1})['generation'], 1)

    def test_a_failed_or_missing_receipt_is_a_setup_failure(self):
        for code, receipt in ((1, {'check': 'first-recording-key', 'status': 'FAIL', 'error': 'x'}),
                              (0, {'check': 'other', 'status': 'PASS'})):
            with self.subTest(receipt), self.assertRaises(V.SetupError):
                self.outcome(code, receipt)
