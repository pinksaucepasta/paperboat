"""mail.tm is a third party: 429, 5xx and network errors are retried with bounded backoff (Retry-After honoured),
a plain refusal (4xx) is not, and the last failure is named after five tries. Runs the real console_signup.mjs under node."""
import json
import shutil
import subprocess
import unittest

from e2e.core import config

MODULE = config.REPO / 'tools' / 'device-smoke' / 'console_signup.mjs'


def run(replies):
    """mailtm() against a fetch that answers `replies` in turn (an int is a status, 'net' a network error)."""
    script = f'''import * as m from {json.dumps(MODULE.as_uri())}
const replies = {json.dumps(replies)}
const waits = []
let calls = 0
globalThis.fetch = async () => {{
  const r = replies[calls++]
  if (r === "net") throw new Error("fetch failed")
  const status = typeof r === "number" ? r : r.status
  return {{ ok: status < 400, status, headers: new Map(r.retryAfter ? [["retry-after", String(r.retryAfter)]] : []), json: async () => ({{ ok: true }}) }}
}}
let result
try {{ result = {{ value: await m.mailtm("/messages", "t", undefined, async (ms) => waits.push(ms)) }} }} catch (error) {{ result = {{ error: error.message }} }}
console.log(JSON.stringify({{ ...result, calls, waits }}))'''
    done = subprocess.run(['node', '--input-type=module', '-e', script], capture_output=True, text=True, timeout=60)
    assert done.returncode == 0, done.stderr
    return json.loads(done.stdout)


@unittest.skipUnless(shutil.which('node'), 'no node on this host')
class MailTmRetry(unittest.TestCase):
    def test_server_errors_and_network_errors_are_retried_then_succeed(self):
        got = run([503, 'net', 502, 200])
        self.assertEqual((got.get('value'), got['calls'], len(got['waits'])), ({'ok': True}, 4, 3))

    def test_retry_after_is_honoured(self):
        got = run([{'status': 429, 'retryAfter': 7}, 200])
        self.assertEqual(got['calls'], 2)
        self.assertTrue(7000 <= got['waits'][0] < 8000, got['waits'])

    def test_a_plain_refusal_is_not_retried(self):
        got = run([401, 200])
        self.assertEqual((got['calls'], got['error']), (1, 'mail.tm /messages: HTTP 401'))

    def test_gives_up_after_five_tries_naming_the_last_failure(self):
        got = run([500, 500, 500, 500, 503, 200])
        self.assertEqual((got['calls'], len(got['waits']), got['error']), (5, 4, 'mail.tm /messages: HTTP 503'))
        self.assertLess(sum(got['waits']), 65000)

    def test_network_error_on_the_last_try_is_named(self):
        got = run(['net'] * 5)
        self.assertEqual((got['calls'], got['error']), (5, 'mail.tm /messages: fetch failed'))


if __name__ == '__main__':
    unittest.main()
