"""The disposable inbox is our own Mailpit when E2E_MAIL_URL is set: against a fake Mailpit (basic auth checked) the real
console_signup.mjs / authkit.mjs run under node. No network but loopback, no real address or credential."""
import json
import os
import shutil
import subprocess
import tempfile
import threading
import unittest
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path
from unittest import mock

from e2e.core import config, verdict as V

SIGNUP = config.REPO / 'tools' / 'device-smoke' / 'console_signup.mjs'
AUTHKIT = config.REPO / 'e2e' / 'suites' / 'golden' / 'browser' / 'authkit.mjs'
USER, PASSWORD, DOMAIN = 'u-example', 'p-example', 'mail.example.test'
ADDRESS = f'gp-0123456789@{DOMAIN}'


class Fake(BaseHTTPRequestHandler):
    """messages: {id: (to, subject, text)}; script: statuses to answer first (in order); log: [(method, path)]."""
    def log_message(self, *args):
        pass

    def reply(self, status, body=None):
        data = json.dumps(body if body is not None else {}).encode()
        self.send_response(status)
        self.send_header('content-type', 'application/json')
        self.send_header('content-length', str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def handle_any(self):
        import base64
        server = self.server
        server.log.append((self.command, self.path))
        length = int(self.headers.get('content-length') or 0)
        body = json.loads(self.rfile.read(length)) if length else None
        if self.headers.get('authorization') != 'Basic ' + base64.b64encode(f'{server.user}:{PASSWORD}'.encode()).decode():
            return self.reply(401)
        if server.script:
            return self.reply(server.script.pop(0))
        path, _, query = self.path.partition('?')
        if self.command == 'GET' and path == '/api/v1/search':
            to = query.split('to%3A', 1)[-1] if 'to%3A' in query else ''
            return self.reply(200, {'messages_count': 0, 'messages': [
                {'ID': i, 'Subject': m[1], 'Snippet': '', 'Created': '2026-12-02T10:00:00Z'}
                for i, m in server.messages.items() if m[0] == to.replace('%40', '@')]})
        if self.command == 'GET' and path.startswith('/api/v1/message/'):
            i = path.rsplit('/', 1)[1]
            to, subject, text = server.messages[i]
            return self.reply(200, {'ID': i, 'Subject': subject, 'Text': text, 'HTML': '', 'Created': '2026-12-02T10:00:00Z'})
        if self.command == 'DELETE' and path == '/api/v1/messages':
            for i in body['IDs']:
                server.messages.pop(i, None)
            return self.reply(200, 'ok')
        self.reply(404)

    do_GET = do_DELETE = do_POST = handle_any


class Case(unittest.TestCase):
    def setUp(self):
        self.server = HTTPServer(('127.0.0.1', 0), Fake)
        self.server.user, self.server.messages, self.server.script, self.server.log = USER, {}, [], []
        threading.Thread(target=self.server.serve_forever, daemon=True).start()
        self.addCleanup(self.server.server_close)
        self.addCleanup(self.server.shutdown)

    def node(self, body, user=USER):
        env = {**os.environ, 'E2E_MAIL_URL': f'http://127.0.0.1:{self.server.server_port}', 'E2E_MAIL_USER': user,
               'E2E_MAIL_PASSWORD': PASSWORD, 'E2E_MAIL_DOMAIN': DOMAIN}
        script = f'import * as m from {json.dumps(SIGNUP.as_uri())}\nlet result\ntry {{ result = {{ value: await (async () => {{ {body} }})() }} }} ' \
                 'catch (error) { result = { error: error.message } }\nconsole.log(JSON.stringify(result))'
        done = subprocess.run(['node', '--input-type=module', '-e', script], capture_output=True, text=True, timeout=120, env=env)
        self.assertEqual(done.returncode, 0, done.stderr)
        return json.loads(done.stdout)


@unittest.skipUnless(shutil.which('node'), 'no node on this host')
class MailpitInbox(Case):
    def test_a_new_inbox_needs_no_network(self):
        got = self.node('return await m.newInbox("gp", (n) => Buffer.alloc(n, 1))')
        self.assertEqual(got['value']['mailToken'], got['value']['email'])
        self.assertRegex(got['value']['email'], rf'^gp-0101010101@{DOMAIN}$')
        self.assertEqual(self.server.log, [])

    def test_a_message_is_found_by_recipient_read_and_then_deleted(self):
        self.server.messages = {'a1': (ADDRESS, 'Your code', 'code 123456'), 'b2': ('other@' + DOMAIN, 'x', 'code 999999')}
        got = self.node(f'const seen = new Set(); const mail = await m.waitMessage("{ADDRESS}", seen, (x) => /\\b\\d{{6}}\\b/.test(x.text), 20000); return {{ text: mail.text, subject: mail.subject, seen: [...seen] }}')
        self.assertEqual(got['value'], {'text': 'code 123456', 'subject': 'Your code', 'seen': ['a1']})
        self.assertEqual(list(self.server.messages), ['b2'])  # only the one read is deleted

    def test_seen_ids_are_ignored_and_a_silent_inbox_times_out_to_null(self):
        self.server.messages = {'a1': (ADDRESS, 's', 'code 123456')}
        got = self.node(f'return await m.waitMessage("{ADDRESS}", new Set(["a1"]), () => true, 2500)')
        self.assertEqual(got, {'value': None})
        self.assertIn('a1', self.server.messages)

    def test_a_503_is_retried_then_succeeds(self):
        self.server.script = [503]
        self.server.messages = {'a1': (ADDRESS, 's', 'code 123456')}
        got = self.node(f'return (await m.listMessages("{ADDRESS}")).map((x) => x.id)')
        self.assertEqual(got, {'value': ['a1']})
        self.assertEqual(len(self.server.log), 2)

    def test_wrong_credentials_are_refused_at_once_and_the_harness_names_the_service(self):
        got = self.node(f'return await m.listMessages("{ADDRESS}")', user='nobody')
        self.assertEqual(got, {'error': 'mailpit GET /api/v1/search: HTTP 401'})
        self.assertEqual(len(self.server.log), 1)

    def test_an_inbox_that_refuses_is_a_setup_failure_in_the_health_check(self):
        staged = Path(tempfile.mkdtemp())  # console_signup.mjs sits beside the drivers on a runner
        self.addCleanup(shutil.rmtree, staged, True)
        for path in [*AUTHKIT.parent.glob('*.mjs'), SIGNUP]:
            shutil.copy(path, staged / path.name)
        identity = staged / 'identity.json'
        identity.write_text(json.dumps({'email': ADDRESS, 'password': 'x', 'mailToken': ADDRESS}))
        script = f'import {{ ensureInbox }} from {json.dumps((staged / 'authkit.mjs').as_uri())}\ntry {{ await ensureInbox({json.dumps(str(identity))}) }} catch (error) {{ console.log(JSON.stringify({{ name: error.constructor.name, message: error.message }})) }}'
        env = {**os.environ, 'E2E_MAIL_URL': f'http://127.0.0.1:{self.server.server_port}', 'E2E_MAIL_USER': 'nobody',
               'E2E_MAIL_PASSWORD': PASSWORD}
        done = subprocess.run(['node', '--input-type=module', '-e', script], capture_output=True, text=True, timeout=120, env=env)
        got = json.loads(done.stdout)
        self.assertEqual(got['name'], 'HarnessError', done.stderr)
        self.assertIn('the disposable mail service failed its health check: mailpit GET /api/v1/search: HTTP 401', got['message'])


class Config(unittest.TestCase):
    def test_mail_tm_unless_the_url_is_set_and_credentials_come_from_a_file(self):
        with mock.patch.dict(os.environ, {}, clear=False), mock.patch.object(config, 'setting', side_effect=lambda k, s=None, default=None: default):
            self.assertEqual(config.mail(), {})
        with tempfile.TemporaryDirectory() as d:
            cred = Path(d) / 'cred'
            cred.write_text(f'user={USER}\npassword={PASSWORD}\nurl=ignored\n')
            values = {'E2E_MAIL_URL': 'https://mail.example.test', 'E2E_MAIL_CRED': str(cred)}
            with mock.patch.object(config, 'setting', side_effect=lambda k, s=None, default=None: values.get(k, default)):
                self.assertEqual(config.mail(), {'E2E_MAIL_URL': 'https://mail.example.test', 'E2E_MAIL_USER': USER, 'E2E_MAIL_PASSWORD': PASSWORD})
                cred.write_text('user=\n')
                with self.assertRaises(V.SetupError):
                    config.mail()


if __name__ == '__main__':
    unittest.main()
