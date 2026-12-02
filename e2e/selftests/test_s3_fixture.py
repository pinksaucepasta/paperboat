"""The public S3 fixture (e2e/fixtures/s3_fixture.py): keys never on argv and only in 0600 files, the port taken by flock with
a fallback to the next one and a setup failure when all are taken, stop removing the run, and the lego DNS hook."""
import fcntl
import os
import stat
import subprocess
import tempfile
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest import mock

from e2e.core import verdict as V
from e2e.fixtures import s3_fixture as S
from e2e.selftests.test_g31k import Ticket


class Start(unittest.TestCase):
    def setUp(self):
        self.calls = []
        self.state = tempfile.mkdtemp()
        cert, key = Path(self.state, 'c.crt'), Path(self.state, 'c.key')
        cert.write_text('CERT\n'), key.write_text('KEY\n')
        patches = [mock.patch.object(S, 'settings', return_value=('fixhost', 's3.smoke.example.test', Path(self.state))),
                   mock.patch.object(S, 'ensure_a_record'), mock.patch.object(S, 'ensure_cert', return_value=(cert, key)),
                   mock.patch.object(S, 'wait_ready'), mock.patch.object(S, 'ssh', side_effect=self.ssh)]
        for p in patches:
            p.start()
            self.addCleanup(p.stop)
        self.answer = SimpleNamespace(returncode=0, stdout='9441\n', stderr='')

    def ssh(self, host, script, input=None, timeout=120):
        self.calls.append((host, script, input))
        return self.answer if 'cat > "$run/env"' in script else SimpleNamespace(returncode=0, stdout='', stderr='')

    def test_keys_reach_the_gateway_on_stdin_only_and_live_in_0600_files_until_cleanup(self):
        t = Ticket()
        store = S.start(t)
        self.assertEqual(store.endpoint, 'https://s3.smoke.example.test:9441')
        self.assertEqual(store.bucket, 's3fix-abc-12')
        access, secret = t.secrets
        for path, value in ((store.access_key_file, access), (store.secret_key_file, secret)):
            self.assertEqual(stat.S_IMODE(os.stat(path).st_mode), 0o600)
            self.assertEqual(Path(path).read_text().strip(), value)
        for _, script, _ in self.calls:
            self.assertNotIn(access, script)
            self.assertNotIn(secret, script)
        self.assertIn(f'ROOT_ACCESS_KEY_ID={access}', self.calls[-1][2])
        for _, action in reversed(t.cleanups):
            action()
        self.assertFalse(Path(store.access_key_file).exists())
        self.assertIn('rm -rf /var/tmp/s3fix/runs/s3fix-abc-12', self.calls[-1][1])

    def test_every_port_taken_is_a_setup_failure_naming_the_limit(self):
        self.answer = SimpleNamespace(returncode=75, stdout='', stderr='')
        with self.assertRaisesRegex(V.SetupError, 'all 10 S3 fixture ports'):
            S.start(Ticket())


class Launch(unittest.TestCase):
    """The host script itself, run locally against a fake versitygw: env read then deleted, a held port skipped."""

    def test_a_held_port_is_skipped_and_stop_removes_the_run(self):
        base = tempfile.mkdtemp()
        fake = Path(base, 'bin', f'versitygw-{S.VGW_VERSION}')
        fake.parent.mkdir()
        fake.write_text('#!/bin/sh\necho "$ROOT_ACCESS_KEY_ID $VGW_PORT" > "$3/../seen"\nexec sleep 60\n')
        fake.chmod(0o755)
        run_dir = f'{base}/runs/r1'
        with mock.patch.object(S, 'BASE', base), open(f'{base}/port-9440.lock', 'w') as held:
            fcntl.flock(held, fcntl.LOCK_EX | fcntl.LOCK_NB)
            done = subprocess.run(['bash', '-c', S.launch_script(run_dir, 'bkt')], input='ROOT_ACCESS_KEY_ID=AK1\n',
                                  capture_output=True, text=True, timeout=30)
        self.assertEqual((done.returncode, done.stdout.strip()), (0, '9441'), done.stderr)
        for _ in range(50):
            if Path(run_dir, 'seen').exists():
                break
            subprocess.run(['sleep', '0.1'], check=True)
        self.assertEqual(Path(run_dir, 'seen').read_text().strip(), 'AK1 :9441')
        self.assertFalse(Path(run_dir, 'env').exists())
        self.assertTrue(Path(run_dir, 'data', 'bkt').is_dir())
        stopped = subprocess.run(['bash', '-c', S.stop_script(run_dir)], capture_output=True, timeout=30)
        self.assertEqual(stopped.returncode, 0)
        self.assertFalse(Path(run_dir).exists())


class DnsHook(unittest.TestCase):
    def test_present_writes_the_txt_record_and_cleanup_deletes_that_one(self):
        state = tempfile.mkdtemp()
        env = {'S3FIX_STATE': state, 'S3FIX_FIXTURES_URL': 'https://api.example.test/v1/test-fixtures',
               'S3FIX_FIXTURES_TOKEN_FILE': '/nonexistent'}
        calls = []

        def call(method, path, body=None, api=None):
            calls.append((method, path, body))
            return {'id': 'rec9'} if method == 'POST' else None
        with mock.patch.dict(os.environ, env), mock.patch.object(S, 'call', side_effect=call):
            S.dns_hook('present', '_acme-challenge.s3.smoke.example.test.', 'tok')
            S.dns_hook('cleanup', '_acme-challenge.s3.smoke.example.test.', 'tok')
        self.assertEqual(calls, [('POST', '/dns', {'type': 'TXT', 'name': '_acme-challenge.s3.smoke.example.test', 'content': 'tok'}),
                                 ('DELETE', '/dns/rec9', None)])
        self.assertEqual(os.listdir(state), [])


if __name__ == '__main__':
    unittest.main()
