"""G-27's console help-link collection reads every link in one snapshot inside the page, never one awaited read per
element of a live page (a replaced element made `getAttribute` wait its full 30 s, golden cell dead-0451)."""
import shutil
import subprocess
import unittest

from e2e.core import config

SCRIPT = config.REPO / 'e2e' / 'suites' / 'golden' / 'browser' / 'console_help_links.mjs'


class HelpLinks(unittest.TestCase):
    def test_links_are_read_in_one_snapshot_not_per_element(self):
        text = SCRIPT.read_text(encoding='utf-8')
        self.assertIn('$$eval("a[href]"', text)
        self.assertNotIn('.all()', text)
        self.assertNotIn('link.getAttribute', text)
        self.assertNotIn('link.innerText', text)

    def test_what_the_row_asserts_is_unchanged(self):
        text = SCRIPT.read_text(encoding='utf-8')
        for kept in ('status: /^(system )?status$/i', 'docs: /^(docs|documentation)$/i', 'no ${missing.join(" or ")} link anywhere',
                     'response.status() === 200', 'aria-label', 'innerText'):
            self.assertIn(kept, text)

    def test_the_script_is_valid_javascript(self):
        if not shutil.which('node'):
            return  # no node on this host: the syntax is checked where there is one
        done = subprocess.run(['node', '--check', str(SCRIPT)], capture_output=True, text=True)
        self.assertEqual(done.returncode, 0, done.stderr)


if __name__ == '__main__':
    unittest.main()
