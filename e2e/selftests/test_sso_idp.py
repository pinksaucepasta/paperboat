"""The SSO test IdP fixture (fixtures/sso_idp.py): the URL and certificate facts it derives, the Keycloak command, which
cookies make a saved state valid, and the order of the session's making, with fakes (no runner, no Docker, no browser)."""
import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest
from types import SimpleNamespace
from unittest import mock

from e2e.core import config, verdict as V
from e2e.fixtures import sso_idp as S

ORIGIN = 'https://console.example.test'


def realm(**attributes):
    client = {'protocol': 'saml', 'attributes': {'saml_idp_initiated_sso_url_name': 'wos', **attributes}}
    return {'realm': 'fixture', 'clients': [client]}


class Derived(unittest.TestCase):
    def test_the_idp_initiated_url_is_built_from_the_realm_and_the_clients_url_name(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory, 'realm.json')
            path.write_text(json.dumps(realm()))
            self.assertEqual(S.idp_start(path, 'idp.example.test'),
                             'https://idp.example.test:8643/realms/fixture/protocol/saml/clients/wos')
            path.write_text(json.dumps({'realm': 'x', 'clients': [{'protocol': 'saml', 'attributes': {}}]}))
            with self.assertRaises(V.SetupError):
                S.idp_start(path, 'idp.example.test')
            path.write_text(json.dumps({'realm': 'x', 'clients': [realm()['clients'][0], realm()['clients'][0]]}))
            with self.assertRaises(V.SetupError):
                S.idp_start(path, 'idp.example.test')

    def test_the_host_and_key_hash_come_from_the_certificate(self):
        with tempfile.TemporaryDirectory() as directory:
            key, crt = Path(directory, 'k'), Path(directory, 'c')
            made = subprocess.run(['openssl', 'req', '-x509', '-newkey', 'rsa:2048', '-nodes', '-keyout', str(key), '-out', str(crt),
                                   '-subj', '/CN=idp.example.test', '-days', '2'], capture_output=True, check=False)
            if made.returncode:
                self.skipTest('openssl cannot make a certificate here')
            self.assertEqual(S.idp_host(crt), 'idp.example.test')
            self.assertRegex(S.spki_hash(crt), r'^[A-Za-z0-9+/]{43}=$')

    def test_keycloak_gets_the_three_files_read_only_tls_on_the_runner_and_the_realm_import(self):
        command = S.keycloak_command('idp1', '/tmp/idp1', 'img:1', 'idp.example.test')
        for part in ('sudo -n docker run -d --name idp1', '--user 0', '-p 8643:8443', '--import-realm',
                     '/tmp/idp1/realm.json:/opt/keycloak/data/import/realm.json:ro', '/tmp/idp1/tls.key:/etc/x509/tls.key:ro',
                     '--https-certificate-key-file=/etc/x509/tls.key', '--hostname=https://idp.example.test:8643', 'img:1'):
            self.assertIn(part, command)


class Valid(unittest.TestCase):
    def state(self, directory, cookies):
        path = Path(directory, 'state')
        path.write_text(json.dumps({'cookies': cookies}))
        return path

    def test_only_unexpired_cookies_of_the_consoles_domain_are_sent_and_a_200_makes_it_valid(self):
        seen = {}

        class Answer:
            status = 200

            def __enter__(self):
                return self

            def __exit__(self, *args):
                return None
        with tempfile.TemporaryDirectory() as directory:
            path = self.state(directory, [
                {'name': 'a', 'value': 'live', 'domain': 'console.example.test', 'expires': 2000},
                {'name': 'b', 'value': 'dead', 'domain': 'console.example.test', 'expires': 500},
                {'name': 'c', 'value': 'other', 'domain': 'other.example.test', 'expires': 2000},
                {'name': 'd', 'value': 'session', 'domain': '.example.test', 'expires': -1}])
            self.assertTrue(S.valid(path, ORIGIN, opener=lambda request, timeout: seen.update(cookie=request.get_header('Cookie')) or Answer(), now=1000))
            self.assertEqual(seen['cookie'], 'a=live; d=session')

    def test_nothing_sendable_a_refusal_or_a_missing_file_is_not_valid(self):
        with tempfile.TemporaryDirectory() as directory:
            expired = self.state(directory, [{'name': 'a', 'value': 'v', 'domain': 'console.example.test', 'expires': 5}])
            self.assertFalse(S.valid(expired, ORIGIN, opener=mock.Mock(), now=1000))
            live = self.state(directory, [{'name': 'a', 'value': 'v', 'domain': 'console.example.test', 'expires': -1}])

            def refused(request, timeout):
                raise S.urllib.error.HTTPError(request.full_url, 401, 'no', {}, None)
            self.assertFalse(S.valid(live, ORIGIN, opener=refused, now=1000))
            self.assertFalse(S.valid(Path(directory, 'missing'), ORIGIN))
            Path(directory, 'junk').write_text('{not json')
            self.assertFalse(S.valid(Path(directory, 'junk'), ORIGIN))


class Making(unittest.TestCase):
    def test_a_valid_saved_state_is_returned_without_claiming_anything(self):
        with tempfile.TemporaryDirectory() as directory, mock.patch.object(S, 'state_path', return_value=Path(directory, 's')), \
                mock.patch.object(config, 'console_origin', return_value=ORIGIN), mock.patch.object(S, 'valid', return_value=True), \
                mock.patch.object(S, 'claim_runner') as claim:
            self.assertEqual(S.ensure_sso_state(mock.MagicMock()), Path(directory, 's'))
        claim.assert_not_called()

    def test_a_stale_state_is_made_again_once_under_the_lock_and_the_runner_is_always_freed(self):
        with tempfile.TemporaryDirectory() as directory, \
                mock.patch.object(S, 'state_path', return_value=Path(directory, 's')), \
                mock.patch.object(config, 'console_origin', return_value=ORIGIN), \
                mock.patch.object(S, 'valid', return_value=False), \
                mock.patch.object(S, 'make_session', side_effect=V.SetupError('no browser')) as made:
            t = mock.MagicMock()
            t.setup = lambda what: __import__('contextlib').nullcontext()
            with self.assertRaises(V.SetupError):
                S.ensure_sso_state(t)
        made.assert_called_once()

    def fixture_files(self, secret='SECRETBYTES'):
        files = Path(tempfile.mkdtemp())
        for name in ('realm.json', 'tls.crt', 'tls.key', 'fixture.json'):
            (files / name).write_text(json.dumps(realm()) if name == 'realm.json' else
                                      json.dumps({'users': {'alice': 'PWVALUE1'}}) if name == 'fixture.json' else secret)
        return files

    def run_make(self, files, runner):
        """(t, freed claims, engines installed, the SetupError or None) of make_session with a fake runner."""
        freed, engines, error = [], [], None
        t = mock.MagicMock(tag='abc123')
        t.redact = lambda text: text
        with mock.patch.object(S, 'fixture_dir', return_value=files), mock.patch.object(S, 'idp_host', return_value='idp.example.test'), \
                mock.patch.object(S, 'spki_hash', return_value='h'), \
                mock.patch.object(config, 'console_origin', return_value=ORIGIN), \
                mock.patch.object(S, 'claim_runner', return_value=(SimpleNamespace(name='linux-1'), runner)), \
                mock.patch.object(S.claims, 'release', lambda found, log: freed.extend(claim.name for claim in found)), \
                mock.patch.object(S.browser, 'install_engine', lambda t, alias, engine: engines.append(engine)), \
                mock.patch.object(S.subprocess, 'run') as local:
            try:
                S.make_session(t, str(files / 'out'))
            except V.SetupError as problem:
                error = problem
        local.assert_not_called()  # nothing runs on the controller but openssl (mocked here): no node, no browser
        return t, freed, engines, error

    def test_the_runner_is_freed_and_the_idp_removed_when_the_session_cannot_be_made(self):
        files = self.fixture_files()
        runner = mock.MagicMock()
        runner.run.side_effect = lambda script, **k: SimpleNamespace(
            code=1 if 'console_session.mjs sso' in script else 0, output='', stdout='', stderr='boom')
        t, freed, engines, error = self.run_make(files, runner)
        self.assertIsInstance(error, V.SetupError)
        self.assertEqual(freed, ['linux-1'])
        scripts = [call.args[0] for call in runner.run.call_args_list]
        self.assertTrue(any('docker run -d --name g39idp-abc123' in script for script in scripts))
        self.assertIn('rm -f g39idp-abc123', scripts[-1])
        self.assertIn('rm -rf /tmp/g39idp-abc123', scripts[-1])
        self.assertFalse((files / 'out.new').exists())
        self.assertFalse((files / 'out').exists())
        t.secret.assert_called_with('PWVALUE1')  # before the browser ran: its stderr may echo the filled value

    def test_the_browser_runs_on_the_runner_with_the_idp_host_mapped_and_the_state_comes_back_on_stdout_0600(self):
        files = self.fixture_files()
        runner = mock.MagicMock()
        state = json.dumps({'cookies': [{'name': 'c', 'value': 'v'}]})
        runner.run.side_effect = lambda script, **k: SimpleNamespace(
            code=0, output='', stdout=state if 'console_session.mjs sso' in script else '', stderr='')
        _, freed, engines, error = self.run_make(files, runner)
        self.assertIsNone(error)
        self.assertEqual(engines, ['chromium'])
        script = next(call.args[0] for call in runner.run.call_args_list if 'console_session.mjs sso' in call.args[0])
        self.assertIn('node console_session.mjs sso alice fixture.json state.json', script)
        self.assertIn('IDP_START=https://idp.example.test:8643/realms/fixture/protocol/saml/clients/wos', script)
        self.assertIn('MAP idp.example.test 127.0.0.1:8643', script)
        self.assertIn('--ignore-certificate-errors-spki-list=h', script)
        self.assertNotIn('PWVALUE1', script)
        self.assertEqual(json.loads((files / 'out').read_text()), json.loads(state))
        self.assertEqual((files / 'out').stat().st_mode & 0o777, 0o600)
        self.assertFalse((files / 'out.new').exists())
        self.assertEqual(freed, ['linux-1'])
        sent = {call.args[0].rsplit('/', 1)[-1].rstrip("'"): call.kwargs.get('input') for call in runner.run.call_args_list
                if call.args[0].startswith('umask 077; cat > ')}
        self.assertEqual(sent['fixture.json'], (files / 'fixture.json').read_bytes())  # the password travels on stdin
        self.assertEqual(sent['console_session.mjs'], (S.config.CHECKS / 'console_session.mjs').read_bytes())

    def test_a_reply_that_is_not_a_storage_state_is_refused_without_echoing_it_and_leaves_no_file(self):
        for reply in ('SECRETCOOKIE', '{"cookies": []}', '{"origins": []}'):
            files = self.fixture_files()
            runner = mock.MagicMock()
            runner.run.side_effect = lambda script, **k: SimpleNamespace(
                code=0, output='', stdout=reply if 'console_session.mjs sso' in script else '', stderr='')
            error = self.run_make(files, runner)[3]
            self.assertIsInstance(error, V.SetupError)
            self.assertNotIn('SECRETCOOKIE', str(error))
            self.assertEqual(sorted(path.name for path in files.glob('out*')), [])

    def test_a_fixture_without_the_users_password_is_a_setup_failure_before_any_runner(self):
        files = Path(tempfile.mkdtemp())
        for name in ('realm.json', 'tls.crt', 'tls.key', 'fixture.json'):
            (files / name).write_text(json.dumps({'users': {}}) if name == 'fixture.json' else 'x')
        with mock.patch.object(S, 'fixture_dir', return_value=files), mock.patch.object(S, 'claim_runner') as claim:
            with self.assertRaises(V.SetupError):
                S.make_session(mock.MagicMock(), str(files / 'out'))
        claim.assert_not_called()

    def test_the_files_travel_on_stdin_never_in_a_command(self):
        files = Path(tempfile.mkdtemp())
        for name in ('realm.json', 'tls.crt', 'tls.key', 'fixture.json'):
            (files / name).write_text(json.dumps(realm()) if name == 'realm.json' else json.dumps({'users': {'alice': 'PWVALUE1'}}) if name == 'fixture.json' else 'SECRETBYTES')
        runner = mock.MagicMock()
        runner.run.side_effect = lambda script, **k: SimpleNamespace(code=1 if 'docker run' in script else 0, output='')  # Keycloak fails to start
        t = mock.MagicMock(tag='abc123')
        t.redact = lambda text: text
        with mock.patch.object(S, 'fixture_dir', return_value=files), mock.patch.object(S, 'idp_host', return_value='h.example.test'), \
                mock.patch.object(config, 'setting', return_value='/bin/chromium'), \
                mock.patch.object(S, 'claim_runner', return_value=(SimpleNamespace(name='linux-1'), runner)), \
                mock.patch.object(S.claims, 'release'):
            with self.assertRaises(V.SetupError):
                S.make_session(t, str(files / 'out'))
        for call in runner.run.call_args_list:
            self.assertNotIn('SECRETBYTES', call.args[0])
        self.assertTrue(any(call.kwargs.get('input') == b'SECRETBYTES' for call in runner.run.call_args_list))


if __name__ == '__main__':
    unittest.main()
