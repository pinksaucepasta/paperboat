"""G-10/G-31: a phase wait that gives up says when the page first left its normal phases and what it showed then,
not only what it showed when the wait ended (G-10 webkit after reload, 2026-12-04)."""
import json
import shutil
import subprocess
import unittest

from e2e.core import config

LIB = config.REPO / 'e2e' / 'suites' / 'golden' / 'browser' / 'lib.mjs'


@unittest.skipUnless(shutil.which('node'), 'no node on this host')
class FirstOff(unittest.TestCase):
    def test_the_first_phase_outside_normal_is_kept_with_its_text(self):
        code = (f"import {{ firstOff }} from {json.dumps(LIB.as_uri())};"
                "let text = 'Connection lost The terminal worker stopped.';"
                "const page = { locator: () => ({ innerText: async () => text }) };"
                "const off = firstOff(page, ['connecting', 'attached']);"
                "for (const p of [null, 'connecting', 'transport-error', 'reconnecting']) {"
                "  await off.note(p); if (p === 'transport-error') text = 'later text' }"
                "console.log(JSON.stringify(off.seen()))")
        done = subprocess.run(['node', '--input-type=module', '-e', code], capture_output=True, text=True)
        self.assertEqual(done.returncode, 0, done.stderr)
        seen = json.loads(done.stdout)
        self.assertRegex(seen, r'^; first transport-error at \d{4}-\d\d-\d\dT[\d:.]+Z: Connection lost The terminal worker stopped\.$')


if __name__ == '__main__':
    unittest.main()
