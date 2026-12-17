"""G-30 web: the Activity page capitalizes an event's phrase (console/lib/logs.ts eventPhrase: "Signed in"), so the
check must match the sign-in row without regard to case (golden 2026-12-17: "just now You Signed in" failed 2 of 3)."""
import re
import unittest
from pathlib import Path

CHECK = Path(__file__).resolve().parents[1] / 'suites/golden/browser/g30_activity.mjs'


class SignInRow(unittest.TestCase):
    def test_every_sign_in_match_ignores_case(self):
        matches = re.findall(r'/signed in/(\w*)\.test', CHECK.read_text())
        self.assertEqual(3, len(matches))
        self.assertTrue(all('i' in flags for flags in matches), matches)


    def test_the_rows_are_table_rows_of_the_logs_page(self):
        # console/components/logs/activity-log.tsx renders tr[data-log-row] since dfa42b78c8; "li time" matched nothing (golden 2026-12-17)
        text = CHECK.read_text()
        self.assertNotIn('"li time[datetime]"', text)
        self.assertIn('tr[data-log-row] time[datetime]', text)


if __name__ == '__main__':
    unittest.main()
