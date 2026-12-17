"""pb ping refuses a --timeout above 1m as invalid arguments (cli/cmd/pb/ping_command.go): every row's ping stays
within it. G-59 and G-60 asked for 90s, so each failed on exit 2 before any network was tried (golden 2026-12-17)."""
import re
import unittest
from pathlib import Path

PING = re.compile(r"""['"]ping['"][^\n]*?['"]--timeout['"],\s*['"](\d+)(s|m)['"]""")


class PingTimeouts(unittest.TestCase):
    def test_no_row_asks_pb_ping_for_more_than_a_minute(self):
        suites = Path(__file__).resolve().parents[1] / 'suites'
        over = [f'{path.name}: {found.group(0)}' for path in sorted(suites.rglob('*.py'))
                for found in PING.finditer(path.read_text())
                if int(found.group(1)) * (60 if found.group(2) == 'm' else 1) > 60]
        self.assertEqual(over, [])


if __name__ == '__main__':
    unittest.main()
