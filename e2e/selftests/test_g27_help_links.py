"""G-27: the console's Help menu must carry Docs and Support links with the configured targets (read, never fetched: the
docs site may not be live and a mailto has nothing to fetch); the status link keeps its "answers" check. The links are
read in one snapshot inside the page, never one awaited read per element (a replaced element made `getAttribute` wait
its full 30 s, golden cell dead-0451)."""
import json
import shutil
import subprocess
import unittest

from e2e.core import config

BROWSER = config.REPO / 'e2e' / 'suites' / 'golden' / 'browser'
SCRIPT = BROWSER / 'console_help_links.mjs'
HELPERS = BROWSER / 'helplinks.mjs'
# the configured targets, never typed here (tools/checks/check_domains.py): every variant below is derived from them
DOCS = config.docs_url()
MAIL = config.support_mailto()
DOCS_HOST = DOCS.split('://', 1)[1].split('/')[0]
MAIL_USER, MAIL_HOST = MAIL[len('mailto:'):].split('@', 1)


def judge(links, docs=DOCS, support=MAIL):
    """helplinks.mjs's judgement of `links` as JSON, run in node."""
    code = (f"import {{ judgeHelp }} from {json.dumps(HELPERS.as_uri())};"
            f"const r = judgeHelp({json.dumps(links)}, {json.dumps(docs)}, {json.dumps(support)});"
            "console.log(JSON.stringify(r.problems))")
    done = subprocess.run(['node', '--input-type=module', '-e', code], capture_output=True, text=True)
    assert done.returncode == 0, done.stderr
    return json.loads(done.stdout)


class HelpLinks(unittest.TestCase):
    def test_links_are_read_in_one_snapshot_not_per_element(self):
        text = SCRIPT.read_text(encoding='utf-8')
        self.assertIn('$$eval', text)
        self.assertNotIn('.all()', text)
        self.assertNotIn('link.getAttribute', text)
        self.assertNotIn('link.innerText', text)

    def test_docs_and_support_are_read_from_the_help_menu_and_never_fetched(self):
        text = SCRIPT.read_text(encoding='utf-8')
        self.assertIn('[role="menu"] a[href]', text)
        self.assertEqual(text.count('page.request.get('), 1, 'only the status link is fetched')
        self.assertIn('the status link answers', text)
        self.assertIn('response.status() === 200', text)

    def test_the_configured_targets_come_from_the_harness(self):
        self.assertTrue(DOCS.startswith('https://') and MAIL.startswith('mailto:') and '@' in MAIL, (DOCS, MAIL))

    def test_the_script_and_helpers_are_valid_javascript(self):
        if not shutil.which('node'):
            return  # no node on this host: the syntax is checked where there is one
        for path in (SCRIPT, HELPERS):
            done = subprocess.run(['node', '--check', str(path)], capture_output=True, text=True)
            self.assertEqual(done.returncode, 0, done.stderr)

    @unittest.skipUnless(shutil.which('node'), 'no node on this host')
    def test_judgement(self):
        ok = [{'label': 'Machines', 'href': '/'}, {'label': 'Docs', 'href': DOCS}, {'label': 'Support', 'href': MAIL}]
        self.assertEqual(judge(ok), [])
        # a trailing slash, host case and a mailto's query or case are the same target
        self.assertEqual(judge([{'label': 'Documentation', 'href': DOCS + '/'},
                                {'label': 'Support', 'href': f'mailto:{MAIL_USER.title()}@{MAIL_HOST.upper()}?subject=hi'}]), [])
        self.assertEqual(judge([{'label': 'Docs', 'href': DOCS}]), ['no Support link in the Help menu'])
        self.assertEqual(judge([{'label': 'Support', 'href': MAIL}]), ['no Docs link in the Help menu'])
        self.assertEqual(judge([]), ['no Docs link in the Help menu', 'no Support link in the Help menu'])
        wrong = judge([{'label': 'Docs', 'href': DOCS + '/other'},
                       {'label': 'Support', 'href': f'mailto:other-{MAIL_USER}@{MAIL_HOST}'}])
        self.assertEqual(len(wrong), 2)
        self.assertIn(f'the Docs link points at {DOCS}/other', wrong[0])
        self.assertIn(f'the Support link points at mailto:other-{MAIL_USER}@{MAIL_HOST}', wrong[1])
        # a Support link that is a web page is not the configured mailto
        self.assertEqual(len(judge([{'label': 'Docs', 'href': DOCS}, {'label': 'Support', 'href': f'https://{DOCS_HOST}/support'}])), 1)


if __name__ == '__main__':
    unittest.main()
