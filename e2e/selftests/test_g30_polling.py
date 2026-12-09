"""G-30 "no per-row polling": a poll shared by every row (the console's presence poll of /api/v1/machines, every ~3 s) is
allowed at its rate, scaled to how long the page was watched; a request per row, or a shared poll much faster than every
3 s, still fails. Runs the real polling.mjs under node."""
import json
from pathlib import Path
import shutil
import subprocess
import unittest

from e2e.core import config

MODULE = config.REPO / 'e2e' / 'suites' / 'golden' / 'browser' / 'polling.mjs'
UUID = '3f2b7c1e-9d4a-4e6b-8a51-0c2d7e9f1a34'


def judge(counted, rows, seconds):
    script = (f'import {{ judgePolling }} from {json.dumps(MODULE.as_uri())}\n'
              f'console.log(JSON.stringify(judgePolling({json.dumps(counted)}, {rows}, {seconds})))')
    done = subprocess.run(['node', '--input-type=module', '-e', script], capture_output=True, text=True, timeout=60)
    assert done.returncode == 0, done.stderr
    return json.loads(done.stdout)


@unittest.skipUnless(shutil.which('node'), 'no node on this host')
class Polling(unittest.TestCase):
    def test_the_observed_shared_presence_poll_passes(self):  # golden cell: /api/v1/machines x20 in 65 s, 2 rows
        self.assertEqual(judge([['/api/v1/machines', 20], ['/api/v1/me', 1]], 2, 65.3), [])

    def test_the_allowance_scales_with_the_window(self):
        self.assertEqual(judge([['/api/v1/machines', 40]], 2, 130), [])
        self.assertEqual(len(judge([['/api/v1/machines', 20]], 2, 20)), 1)  # 20 in 20 s is a poll every second

    def test_a_shared_poll_much_faster_than_three_seconds_fails_and_says_so(self):
        problems = judge([['/api/v1/machines', 60]], 2, 65)
        self.assertEqual(len(problems), 1)
        self.assertIn('/api/v1/machines was fetched 60 times', problems[0])
        self.assertIn('faster than every 3s', problems[0])

    def test_a_path_with_a_row_id_fetched_per_row_fails(self):
        problems = judge([[f'/api/v1/machines/{UUID}', 3], ['/api/v1/machines/7f3a9c2e-1b4d-4c8e-9a62-5d0e8b1f3c47', 3]], 2, 65)
        self.assertEqual(len(problems), 1)
        self.assertIn('a request per row', problems[0])
        self.assertTrue(judge([['/api/v1/activity/12345', 6]], 2, 65))
        self.assertTrue(judge([['/api/v1/events/evt_8f3a2b1c', 6]], 2, 65))

    def test_one_fetch_per_row_at_load_is_not_polling(self):
        self.assertEqual(judge([[f'/api/v1/machines/{UUID}', 1], ['/api/v1/machines/7f3a9c2e-1b4d-4c8e-9a62-5d0e8b1f3c47', 1]], 2, 65), [])

    def test_a_per_row_shape_adds_up_across_ids_and_needs_two_or_more_rows(self):
        many = [[f'/api/v1/machines/{i}{i}{i}{i}', 2] for i in range(1, 5)]  # 4 ids x 2 = 8 >= 2 rows x 2
        self.assertTrue(judge(many, 2, 65))
        self.assertEqual(judge(many, 1, 65), [])  # with one row there is no "per row" to tell from a poll

    def test_the_page_script_uses_the_judge_and_still_checks_per_row_paths(self):
        text = (MODULE.parent / 'g30_activity.mjs').read_text(encoding='utf-8')
        self.assertIn('judgePolling([...counted], shown.length, seconds)', text)
        self.assertIn('the idle activity page requests per row', text)
        self.assertIn('the idle activity page fetched the list', text)

    def test_the_page_script_opens_logs_checks_the_old_address_redirect_and_the_activity_contract(self):
        text = (MODULE.parent / 'g30_activity.mjs').read_text(encoding='utf-8')
        self.assertNotIn('open(h, page, "/activity"', text)  # /activity redirects: open() would fail on the address
        for wanted in ('open(h, page, "/logs"', 'goto(h.origin + "/activity"', 'tr[data-log-row]', 'area=bogus', 'retention_days', 'data-logs-retention'):
            self.assertIn(wanted, text)


if __name__ == '__main__':
    unittest.main()
