"""G-64 and the operator fixture: the floor refusal's words, official version keys, the TOTP vector, the
operator login/policy calls (fake opener: payloads and headers, no network), and the registration."""
import json
import tempfile
import unittest
from pathlib import Path

from e2e.core import meta, plan
from e2e.fixtures import operator_api as O
from e2e.suites.golden import g64_update_floor as row

FLOOR = '2026.12.1.0'
REFUSAL = (f'Update required: Paperboat {FLOOR} or newer.\n'
           'This Paperboat version is no longer supported. Run `pb update` to continue.')


class Refusal(unittest.TestCase):
    def test_the_three_parts_are_all_required(self):
        self.assertTrue(row.floor_refusal_ok(REFUSAL, FLOOR))
        for missing in (f'Update required: Paperboat 2026.11.1.0 or newer.\nThis Paperboat version is no longer '
                        f'supported. Run `pb update` to continue.',
                        f'Update required: Paperboat {FLOOR} or newer. Run `pb update` to continue.',
                        f'Update required: Paperboat {FLOOR} or newer. This Paperboat version is no longer supported.',
                        ''):
            self.assertFalse(row.floor_refusal_ok(missing, FLOOR), missing[:40])

    def test_official_versions_sort_and_dev_builds_do_not_parse(self):
        self.assertLess(row.release_key('2026.11.9.2'), row.release_key('2026.12.1.0'))
        for version in ('dev-abcdef1', '2026.12.1', 'v2026.12.1.0', ''):
            with self.assertRaises(ValueError):
                row.release_key(version)


class Totp(unittest.TestCase):
    def test_the_rfc_6238_sha1_vector(self):
        # ASCII "12345678901234567890" in base32; T=59 s is the RFC's count-1 test: 287082 (6 digits).
        self.assertEqual('287082', O.totp('GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ', now=59))


class FakeOpener:
    def __init__(self, answers):
        self.answers, self.requests = list(answers), []

    def open(self, request, timeout=30):
        self.requests.append(request)
        body = json.loads(request.data) if request.data else None
        return FakeResponse(self.answers.pop(0), body)


class FakeResponse:
    status = 200

    def __init__(self, payload, request_body):
        self.payload, self.request_body = payload, request_body

    def read(self):
        return json.dumps(self.payload).encode()

    def __enter__(self):
        return self

    def __exit__(self, *args):
        return False


class OperatorCalls(unittest.TestCase):
    def operator(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        cred = Path(directory.name) / 'cred'
        cred.write_text('operator@example.test\nthe-password\nGEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ\n')
        opener = FakeOpener([
            {'data': {'csrf_token': 'pending', 'mfa': 'verify'}},
            {'data': {'csrf_token': 'csrf-token', 'mfa': 'verified'}},
            {'data': {'revision': 7, 'minimum_version': '', 'reason': ''}},
            {'data': {'revision': 8, 'minimum_version': FLOOR, 'reason': 'why'}},
        ])
        return O.Operator('https://api.example.test', cred, opener=opener), opener

    def test_login_then_floor_set_at_the_current_revision(self):
        operator, opener = self.operator()
        operator.login()
        self.assertEqual('csrf-token', operator.csrf)
        operator.set_floor(FLOOR, 'why')
        login, verify, policy, put = opener.requests
        self.assertEqual({'email': 'operator@example.test', 'password': 'the-password'},
                         json.loads(login.data))
        self.assertIn('code', json.loads(verify.data))
        self.assertEqual('GET', policy.get_method())
        self.assertEqual('PUT', put.get_method())
        self.assertEqual({'expected_revision': 7, 'minimum_version': FLOOR, 'reason': 'why'}, json.loads(put.data))
        headers = {k.lower(): v for k, v in put.headers.items()}
        self.assertEqual('csrf-token', headers['x-csrf-token'])
        self.assertEqual('client-update-policy', headers['operator-target'])
        self.assertEqual('why', headers['operator-reason'])
        self.assertTrue(headers['idempotency-key'])

    def test_a_missing_credential_file_is_a_setup_error_naming_the_path(self):
        operator = O.Operator('https://api.example.test', '/none/cred')
        with self.assertRaisesRegex(Exception, 'cannot be read'):
            operator.login()


class Registration(unittest.TestCase):
    def test_the_row_is_linux_only_own_with_the_published_release(self):
        test = meta.collect()['G-64']
        self.assertEqual(('linux',), test.platforms)
        self.assertIn('floor-not-set', test.breaks)
        self.assertIn('published-release', test.needs)
        self.assertIn('devices:2', test.needs)
        self.assertEqual(plan.OWN, plan.kind('G-64'))


if __name__ == '__main__':
    unittest.main()
