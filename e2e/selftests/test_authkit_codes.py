"""AuthKit says "Invalid one-time code" for a code read from the disposable inbox: the newest unused mail is read and
submitted again, up to two more times; a code that is accepted ends it. Runs the real codes.mjs under node."""
import json
import shutil
import subprocess
import unittest

from e2e.core import config

MODULE = config.REPO / 'e2e' / 'suites' / 'golden' / 'browser' / 'codes.mjs'


def node(body):
    script = f'import * as m from {json.dumps(MODULE.as_uri())}\n{body}'
    done = subprocess.run(['node', '--input-type=module', '-e', script], capture_output=True, text=True, timeout=60)
    assert done.returncode == 0, done.stderr
    return json.loads(done.stdout)


def flow(first, refusals, mails):
    """submitCodes with a page that refuses the first `refusals` submissions and an inbox that holds `mails` in turn."""
    return node(f'''
let refusals = {refusals}
const inbox = {json.dumps(mails)}
const sent = []
const outcome = await m.submitCodes({{
  code: {json.dumps(first)},
  submit: async (code) => sent.push(code),
  rejected: async () => refusals-- > 0,
  readNewest: async (submitted) => {{ const code = inbox.shift() ?? null; return code && !submitted.has(code) ? code : null }},
}})
console.log(JSON.stringify({{ outcome, sent }}))''')


@unittest.skipUnless(shutil.which('node'), 'no node on this host')
class Codes(unittest.TestCase):
    def test_an_accepted_code_is_submitted_once(self):
        self.assertEqual(flow('111111', 0, ['222222']), {'outcome': {'submitted': ['111111'], 'rejected': False},
                                                         'sent': ['111111']})

    def test_a_rejected_code_is_replaced_by_the_newest_unused_one(self):
        self.assertEqual(flow('111111', 1, ['222222']),
                         {'outcome': {'submitted': ['111111', '222222'], 'rejected': False}, 'sent': ['111111', '222222']})

    def test_two_extra_tries_at_most_and_the_last_refusal_is_reported(self):
        done = flow('111111', 9, ['222222', '333333', '444444'])
        self.assertEqual(done['sent'], ['111111', '222222', '333333'])
        self.assertTrue(done['outcome']['rejected'])

    def test_with_no_new_mail_it_stops_and_reports_the_refusal(self):
        done = flow('111111', 9, [])
        self.assertEqual((done['sent'], done['outcome']['rejected']), (['111111'], True))

    def test_the_newest_unused_mail_wins_and_a_submitted_code_is_ignored(self):
        got = node('''console.log(JSON.stringify([
  m.newestUnused([{ createdAt: "2026-12-02T00:10:00Z", code: "111111" }, { createdAt: "2026-12-02T00:12:00Z", code: "222222" },
                  { createdAt: "2026-12-02T00:11:00Z", code: "333333" }], new Set()),
  m.newestUnused([{ createdAt: "2026-12-02T00:10:00Z", code: "111111" }, { createdAt: "2026-12-02T00:12:00Z", code: "222222" }],
                 new Set(["222222"])),
  m.newestUnused([{ createdAt: "2026-12-02T00:12:00Z" }, { createdAt: "2026-12-02T00:10:00Z", code: "111111" }], new Set(["111111"])),
]))''')
        self.assertEqual(got, ['222222', '111111', None])

    def test_the_hosted_pages_message_is_recognised_and_other_text_is_not(self):
        got = node('console.log(JSON.stringify([m.INVALID.test("Verify your email Invalid one-time code Resend now"), '
                   'm.INVALID.test("Enter the code sent to you"), m.EXTRA]))')
        self.assertEqual(got, [True, False, 2])

    def test_the_sign_up_form_uses_it_and_still_waits_for_the_console(self):
        text = (MODULE.parent / 'authkit.mjs').read_text(encoding='utf-8')
        self.assertIn('submitCodes({ code: sixDigits(mail)', text)
        self.assertIn('await toConsole(origin, page)', text)  # the row's own assertion: the console, not the hosted pages
        self.assertIn('while (!onConsole(origin, new URL(page.url())))', text)  # waits for the console, skipping the passkey page
        self.assertIn('await skipPasskey(page)', text)
        self.assertIn('/passkey\\/enroll/', text)


if __name__ == '__main__':
    unittest.main()
