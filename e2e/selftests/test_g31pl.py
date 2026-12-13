"""G-57 plan loss (planloss_g31 + stripe_sandbox.py cancel-team): the Stripe cancel is sent only for the team's own fresh
test-mode customer, the smoke's receipt and the recording row become the verdict, and without the cancel (the sabotage) the
step fails. Stripe, ssh, the SQL tool and the smoke are mocks; the smoke's own logic is its own."""
import json
import os
import subprocess
import sys
import tempfile
import time
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest import mock

from e2e.core import config, meta, verdict as V
from e2e.fixtures import planloss_g31 as PL

sys.path.insert(0, str(config.DEVICE_SMOKE))
import stripe_sandbox as SS  # noqa: E402

REC = 'rec_0123abcd-0000-4000-8000-0123456789ab'


class FakeStripe:
    def __init__(self, customers, subs):
        self.customers, self.subs, self.calls = customers, subs, []

    def __call__(self, method, path, fields=None, expect=(200,)):
        self.calls.append((method, path))
        if path == '/v1/customers':
            return 200, {'data': self.customers}
        if path == '/v1/subscriptions':
            return 200, {'data': self.subs}
        if method == 'DELETE':
            return 200, {'id': path.rsplit('/', 1)[1], 'status': 'canceled', 'canceled_at': 1}
        raise AssertionError(path)


def customer(team='gpteam-abc-12', created=None, livemode=False, email='gp-0a1b2c3d@example.test'):
    return {'id': 'cus_1', 'livemode': livemode, 'email': email, 'created': created or time.time() - 60,
            'metadata': {'workspace_id': 'team:' + team}}


class StripeCancel(unittest.TestCase):
    def test_the_teams_one_live_subscription_is_deleted(self):
        call = FakeStripe([customer(), {**customer('other'), 'id': 'cus_2'}],
                          [{'id': 'sub_1', 'status': 'active'}, {'id': 'sub_0', 'status': 'canceled'}])
        out = SS.cancel_now(call, SS.team_customer(call, 'gp-0a1b2c3d@example.test', 'gpteam-abc-12'))
        self.assertEqual(out['status'], 'canceled')
        self.assertIn(('DELETE', '/v1/subscriptions/sub_1'), call.calls)

    def test_refused_before_any_change(self):
        cases = {'not a harness address': ('alice@example.test', [customer()]),
                 'live mode': ('gp-0a1b2c3d@example.test', [customer(livemode=True)]),
                 'old customer': ('gp-0a1b2c3d@example.test', [customer(created=time.time() - 7 * 3600)]),
                 'another address': ('gp-0a1b2c3d@example.test', [customer(email='gp-ffffffff@example.test')]),
                 'no team customer': ('gp-0a1b2c3d@example.test', [customer('other')])}
        for name, (email, customers) in cases.items():
            with self.subTest(name):
                call = FakeStripe(customers, [{'id': 'sub_1', 'status': 'active'}])
                with self.assertRaises(SS.Refused):
                    SS.cancel_now(call, SS.team_customer(call, email, 'gpteam-abc-12'))
                self.assertNotIn('DELETE', [m for m, _ in call.calls])

    def test_main_answers_one_json_line_and_never_the_key(self):
        with tempfile.NamedTemporaryFile('w', suffix='.key') as key:
            key.write('sk_test_' + 'x' * 24)
            key.flush()
            with mock.patch.object(SS, 'client', return_value=FakeStripe([customer()], [{'id': 'sub_1', 'status': 'active'}])), \
                    mock.patch('builtins.print') as printed:
                code = SS.main([key.name, 'cancel-team', 'gp-0a1b2c3d@example.test', 'gpteam-abc-12'])
        self.assertEqual(code, 0)
        line = printed.call_args[0][0]
        self.assertEqual(json.loads(line)['subscription'], 'sub_1')
        self.assertNotIn('sk_test_', line)


class Verdict(unittest.TestCase):
    receipt = {'check': 'recordings-plan-loss', 'status': 'PASS', 'phases': ['new_start_refused'], 'recording': REC,
               'armed_at': 1000.0, 'lost_at': 1040.0}

    def test_a_pass_receipt_is_returned(self):
        self.assertEqual(PL.judge(0, 'x\n' + json.dumps(self.receipt) + '\n')['recording'], REC)

    def test_failures(self):
        for name, (code, out) in {'nonzero': (1, json.dumps(self.receipt)), 'no receipt': (0, 'boom'),
                                  'no refused start': (0, json.dumps({**self.receipt, 'phases': []})),
                                  'no recording': (0, json.dumps({**self.receipt, 'recording': ''}))}.items():
            with self.subTest(name), self.assertRaises(V.CheckFailed):
                PL.judge(code, out)

    def test_the_row_must_be_kept_and_ended_at_the_loss(self):
        good = {'state': 'ended', 'segments': 2, 'ended_at': 1041.0}
        self.assertIsNone(PL.ended_at_loss(good, self.receipt))
        for name, row in {'gone': None, 'still recording': {**good, 'state': 'recording'},
                          'no segments': {**good, 'segments': 0}, 'late end': {**good, 'ended_at': 1200.0},
                          'ended before the recording': {**good, 'ended_at': 900.0}}.items():
            with self.subTest(name):
                self.assertIsNotNone(PL.ended_at_loss(row, self.receipt))

    def test_the_smoke_runs_with_the_plan_staying_lost_and_a_bounded_wait(self):
        argv = PL.command('gpteam-abc-12', 'm1', '/tmp/v')
        self.assertIn('--plan-stays-lost', argv)
        self.assertEqual(argv[argv.index('--wait-minutes') + 1], str(PL.WAIT_MINUTES))


FAKE_SMOKE = """import json, os, sys, time
print(json.dumps({'armed': True, 'recording': %(rec)r}), flush=True)
deadline = time.time() + 5
while not os.path.exists(%(flag)r):
    if time.time() > deadline:
        print(json.dumps({'check': 'recordings-plan-loss', 'status': 'PASS', 'phases': []})); sys.exit(1)
    time.sleep(0.05)
print(json.dumps({'check': 'recordings-plan-loss', 'status': 'PASS', 'phases': ['new_start_refused'], 'recording': %(rec)r,
                  'armed_at': time.time() - 2, 'lost_at': time.time()}))
"""


class T:
    def __init__(self):
        self.notes, self.logs = {}, []

    def check(self, condition, message):
        if not condition:
            raise V.CheckFailed(message)

    def note(self, key, value):
        self.notes[key] = value

    def log(self, text):
        self.logs.append(text)

    def redact(self, text):
        return text

    def wait_until(self, probe, timeout, what, interval=1.0):
        try:
            return probe()
        except AssertionError as error:
            raise V.CheckFailed(f'{what}: {error}') from None


class Step(unittest.TestCase):
    def run_step(self, sabotage):
        directory = tempfile.mkdtemp()
        flag, script = Path(directory, 'cancelled'), Path(directory, 'smoke.py')
        script.write_text(FAKE_SMOKE % {'rec': REC, 'flag': str(flag)})
        sent = []
        team = SimpleNamespace(id='gpteam-abc-12')
        owner = SimpleNamespace(email='gp-0a1b2c3d@example.test')
        client = SimpleNamespace(env=lambda: dict(os.environ))
        row = lambda *_: {'state': 'ended', 'segments': 1, 'ended_at': time.time() - 1}
        with mock.patch.object(PL, 'command', return_value=[sys.executable, str(script)]), \
                mock.patch.object(PL, 'cancel', side_effect=lambda e, t: sent.append((e, t)) or flag.touch() or {'status': 'canceled'}), \
                mock.patch.object(PL, 'recording_row', side_effect=row):
            t = T()
            try:
                return PL.step(t, client, team, owner, 'm1', '/tmp/v', sabotage=sabotage), sent
            finally:
                self.assertTrue(t.logs)

    def test_the_cancel_after_arming_ends_the_plan_and_passes(self):
        receipt, sent = self.run_step(False)
        self.assertEqual(receipt['recording'], REC)
        self.assertEqual(sent, [('gp-0a1b2c3d@example.test', 'gpteam-abc-12')])

    def test_sabotage_no_cancel_fails_the_step(self):
        with self.assertRaises(V.CheckFailed):
            self.run_step(True)

    def test_the_cancel_runs_on_the_key_host_with_only_the_key_path(self):
        done = subprocess.CompletedProcess([], 0, json.dumps({'subscription': 'sub_1', 'status': 'canceled'}), '')
        values = {'SMOKE_STRIPE_SANDBOX_HOST': 'keyhost', 'SMOKE_STRIPE_SANDBOX_KEY_FILE': '/srv/key.path'}
        with mock.patch.object(PL.config, 'setting', side_effect=lambda env, smoke=None, default=None: values[smoke]), \
                mock.patch.object(PL.subprocess, 'run', return_value=done) as run:
            self.assertEqual(PL.cancel('gp-0a1b2c3d@example.test', 'gpteam-abc-12')['status'], 'canceled')
        argv = run.call_args[0][0]
        self.assertEqual(argv[:3], ['ssh', '-o', 'BatchMode=yes'])
        self.assertIn('--', argv)
        self.assertIn('ControlMaster=auto', argv)
        self.assertIn('/srv/key.path cancel-team', argv[-1])
        self.assertIn('def cancel_now', run.call_args[1]['input'])
        bad = subprocess.CompletedProcess([], 1, json.dumps({'error': 'Refused: x'}), '')
        with mock.patch.object(PL.config, 'setting', side_effect=lambda env, smoke=None, default=None: values[smoke]), \
                mock.patch.object(PL.subprocess, 'run', return_value=bad), self.assertRaises(V.CheckFailed):
            PL.cancel('gp-0a1b2c3d@example.test', 'gpteam-abc-12')


class Wiring(unittest.TestCase):
    def test_the_sabotage_is_declared_and_the_plan_loss_is_asserted(self):
        test = meta.load('G-57')
        self.assertIn('cancel-not-sent', test.breaks)
        self.assertTrue(any('plan loss' in a for a in test.asserts))


if __name__ == '__main__':
    unittest.main()
