"""daemon_diagnostics.lines: the root daemon's event files, read through its real shell script (sudo -n stripped)."""
import subprocess
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

import daemon_diagnostics


REAL_RUN = subprocess.run  # patch.object below replaces the module's run, which is subprocess.run itself


def without_sudo(argv, **options):
    return REAL_RUN(argv[2:], **options)  # argv is ['sudo', '-n', 'sh', '-c', ...]


class DaemonLines(unittest.TestCase):
    def test_empty_is_no_events_and_missing_fails(self):
        with tempfile.TemporaryDirectory() as root, patch.object(daemon_diagnostics.subprocess, 'run', without_sudo):
            self.assertEqual(daemon_diagnostics.lines(directory=root), [])  # a daemon with no event yet: 0, no error
            Path(root, 'a.ndjson').write_text('{"code":"machine_plan_inactive"}\n{"code":"other"}\n')
            Path(root, 'b.ndjson').write_text('{"code":"machine_plan_inactive"}\n')
            self.assertEqual(len(daemon_diagnostics.lines('machine_plan_inactive', directory=root)), 2)
            with self.assertRaisesRegex(RuntimeError, 'could not read the daemon diagnostics'):
                daemon_diagnostics.lines(directory=str(Path(root, 'missing')))  # never a vacuous 0


if __name__ == '__main__':
    unittest.main()
