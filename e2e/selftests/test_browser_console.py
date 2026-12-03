"""browser/lib.mjs records the page console (console.*, uncaught page and worker errors) into `<stamp>-console.ndjson` under
the driver's out directory, scrubbed, and names the last console errors in a failure. Run in node against a fake playwright."""
import json
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest

from e2e.core import config

LIB = config.REPO / 'e2e' / 'suites' / 'golden' / 'browser' / 'lib.mjs'
FAKE_PLAYWRIGHT = """
const listeners = {}
const context = {
  on: (event, fn) => { listeners[event] = fn },
  setDefaultTimeout() {}, setDefaultNavigationTimeout() {}, pages: () => [], close: async () => {},
}
export default { chromium: { launch: async () => ({ newContext: async () => context, close: async () => {} }) } }
export const emit = (event, value) => listeners[event](value)
"""
DRIVER = """
import { drive, fail } from %(lib)s
import * as fake from %(fake)s
drive(async (h) => {
  await h.context({ label: "a" })
  fake.emit("console", { type: () => "log", text: () => "hello", location: () => ({ url: "https://x.test/app.js?token=1" }) })
  fake.emit("console", { type: () => "error", text: () => "boom for me@example.test", location: () => ({ url: "https://x.test/app.js" }) })
  fake.emit("weberror", { error: () => ({ message: "worker died" }), page: () => null })
  if (h.args.fail) fail("the step failed")
  return {}
})
"""


@unittest.skipUnless(shutil.which('node'), 'no node on this host')
class Console(unittest.TestCase):
    def drive(self, args):
        directory = Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, directory, True)
        (directory / 'fake.mjs').write_text(FAKE_PLAYWRIGHT)
        (directory / 'driver.mjs').write_text(DRIVER % {'lib': json.dumps(LIB.as_uri()), 'fake': json.dumps((directory / 'fake.mjs').as_uri())})
        out = directory / 'out'
        payload = {'origin': 'https://console.example.test', 'args': args, 'env': {}, 'state': str(directory / 's.json'),
                   'out': str(out), 'pw': (directory / 'fake.mjs').as_uri()}
        done = subprocess.run(['node', str(directory / 'driver.mjs')], input=json.dumps(payload), capture_output=True,
                              text=True, timeout=60)
        marker = [line for line in done.stdout.splitlines() if line.startswith('E2E-')][-1]
        lines = [json.loads(line) for file in out.glob('*-console.ndjson') for line in file.read_text().splitlines()]
        return marker, lines

    def test_every_console_line_and_worker_error_is_written_scrubbed(self):
        marker, lines = self.drive({})
        self.assertTrue(marker.startswith('E2E-RESULT'), marker)
        self.assertEqual([(line['type'], line['text']) for line in lines],
                         [('log', 'hello'), ('error', 'boom for <email>'), ('pageerror', 'worker died')])
        self.assertEqual(lines[0]['url'], 'https://x.test/app.js?token=_')

    def test_a_failure_names_the_last_console_errors(self):
        marker, _ = self.drive({'fail': True})
        body = json.loads(marker.split(' ', 1)[1])
        self.assertTrue(marker.startswith('E2E-FAIL'), marker)
        self.assertEqual([entry['type'] for entry in body['consoleErrors']], ['error', 'pageerror'])


if __name__ == '__main__':
    unittest.main()
