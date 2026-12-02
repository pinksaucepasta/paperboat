"""G-28: a GitHub 429 or 5xx on a third-party link is asked again (2, 5, 10 s) and then recorded as unverified, never a
SETUP-FAIL; a 404 or another answer is still a broken link. Runs the real thirdparty.mjs under node."""
import json
import shutil
import subprocess
import unittest

from e2e.core import config

MODULE = config.REPO / 'e2e' / 'suites' / 'golden' / 'browser' / 'thirdparty.mjs'
GH = 'https://github.com/pinksaucepasta/paperboat/blob/main/cli/tools/install.sh'


def node(body):
    script = f'import * as m from {json.dumps(MODULE.as_uri())}\n{body}'
    done = subprocess.run(['node', '--input-type=module', '-e', script], capture_output=True, text=True, timeout=60)
    assert done.returncode == 0, done.stderr
    return json.loads(done.stdout)


def fetch(url, statuses):
    """What getWithRetry answers for `url` when the server says `statuses` in turn: {status, calls, waits}."""
    return node(f'''
const answers = {json.dumps(statuses)}
let calls = 0
const waits = []
const answer = await m.getWithRetry(async () => ({{ status: answers[Math.min(calls++, answers.length - 1)], text: "" }}), {json.dumps(url)},
  {{ sleep: async (ms) => waits.push(ms) }})
console.log(JSON.stringify({{ status: answer.status, calls, waits }}))''')


def judge(url, status):
    return node(f'console.log(JSON.stringify(m.judgeThirdParty({json.dumps(url)}, {status})))')


@unittest.skipUnless(shutil.which('node'), 'no node on this host')
class ThirdParty(unittest.TestCase):
    def test_a_github_503_is_asked_again_with_the_backoff_and_the_good_answer_wins(self):
        self.assertEqual(fetch(GH, [503, 429, 200]), {'status': 200, 'calls': 3, 'waits': [2000, 5000]})

    def test_a_github_link_that_stays_refused_is_asked_four_times_in_all_then_unverified(self):
        for status in (429, 503, 502, 500):
            self.assertEqual(fetch(GH, [status]), {'status': status, 'calls': 4, 'waits': [2000, 5000, 10000]})
            self.assertEqual(judge(GH, status), 'unverified')

    def test_a_404_or_a_good_answer_is_asked_once_and_a_404_is_broken(self):
        self.assertEqual(fetch(GH, [404]), {'status': 404, 'calls': 1, 'waits': []})
        self.assertEqual(fetch(GH, [200]), {'status': 200, 'calls': 1, 'waits': []})
        self.assertEqual(judge(GH, 404), 'broken')
        self.assertEqual(judge(GH, 301), 'broken')
        self.assertEqual(judge(GH, 0), 'broken')

    def test_other_third_parties_are_not_asked_again_and_keep_their_old_judgement(self):
        other = 'https://example.org/page'
        self.assertEqual(fetch(other, [503]), {'status': 503, 'calls': 1, 'waits': []})
        self.assertEqual(judge(other, 503), 'down')
        self.assertEqual(judge(other, 429), 'unverified')
        self.assertEqual(judge(other, 403), 'unverified')
        self.assertEqual(judge(other, 404), 'broken')

    def test_raw_github_hosts_count_as_github_and_lookalikes_do_not(self):
        self.assertEqual(judge('https://raw.githubusercontent.com/x/y/main/install.sh', 503), 'unverified')
        self.assertEqual(judge('https://notgithub.com/x', 503), 'down')
        self.assertEqual(judge('https://github.com.evil.example/x', 503), 'down')

    def test_the_page_script_uses_both_and_still_fails_on_broken_links(self):
        text = (MODULE.parent / 'g28_site.mjs').read_text(encoding='utf-8')
        self.assertIn('getWithRetry(', text)
        self.assertIn('judgeThirdParty(url, status) === "unverified"', text)
        self.assertIn('check(broken.length === 0, `broken links:', text)


if __name__ == '__main__':
    unittest.main()
