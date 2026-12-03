"""AuthKit may offer passkey enrollment after the sign-up code (G-42 2026-12-03 waited 420 s on it): the shared sign-up form
of tools/device-smoke/console_signup.mjs skips it, and leaves a page that is not that offer alone. Runs the real module under node."""
import json
import shutil
import subprocess
import unittest

from e2e.core import config

MODULE = config.REPO / 'tools' / 'device-smoke' / 'console_signup.mjs'


def skip(start_url):
    script = f'''import {{ skipPasskey }} from {json.dumps(MODULE.as_uri())}
let url = {json.dumps(start_url)}, clicked = 0
const page = {{
  url: () => url,
  waitForURL: async (pattern, {{ timeout }}) => {{ if (!pattern.test(url)) throw new Error("timeout") }},
  getByText: (text) => ({{ first: () => ({{ click: async () => (clicked++, (url = "https://app.example.test/")) }}) }}),
}}
await skipPasskey(page)
console.log(JSON.stringify({{ clicked, url }}))'''
    done = subprocess.run(['node', '--input-type=module', '-e', script], capture_output=True, text=True, timeout=60)
    assert done.returncode == 0, done.stderr
    return json.loads(done.stdout)


@unittest.skipUnless(shutil.which('node'), 'no node on this host')
class SignupPasskey(unittest.TestCase):
    def test_the_passkey_offer_is_skipped(self):
        got = skip('https://x.authkit.app/passkey/enroll?state=s')
        self.assertEqual((got['clicked'], got['url']), (1, 'https://app.example.test/'))

    def test_another_page_is_left_alone(self):
        self.assertEqual(skip('https://app.example.test/auth/callback')['clicked'], 0)
