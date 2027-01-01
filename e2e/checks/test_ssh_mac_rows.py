import base64
import pathlib
import subprocess
import unittest
from unittest import mock

import mac_names


# The Mac answers both ways a harness could pick the daemon: a name match also
# finds the user's own `pb daemon status` (888) and an old `pb daemon` (999);
# launchd names only its job's process (555).
def mac(script, timeout=120):
    if 'pgrep' in script:
        return '555 888 999\n'
    if 'launchctl print' in script:
        return 'system/paperboatd = {\n\tstate = running\n\tpid = 555\n}\n'
    return ''


class MacNames(unittest.TestCase):
    def test_the_scripts_use_the_products_names(self):
        host = pathlib.Path(__file__).resolve().parents[2] / 'cli/internal/hostruntime'
        self.assertRegex((host / 'service/service.go').read_text(), rf'DaemonLabel\s+= "{mac_names.DAEMON}"')
        self.assertRegex((host / 'hostinstall/tray_darwin.go').read_text(), rf'trayDarwinLabel\s+= "{mac_names.MENU}"')


class FakeDevice:
    """Records what the Windows target would run on the device."""

    def __init__(self):
        self.calls = []

    def start(self, argv, directory):
        self.calls.append(('later', base64.b64decode(argv[-1]).decode('utf-16-le')))

    def temp_dir(self, prefix):
        return mock.MagicMock()

    def suspend(self, pid):
        self.calls.append(('suspend', pid))

    def resume(self, pid):
        self.calls.append(('resume', pid))

    def ps(self, step, script, **payload):
        self.calls.append((step, payload))
        return 0, ''

    def services(self, pattern):
        return [{'Name': pattern, 'Status': 'Running'}]


if __name__ == '__main__':
    unittest.main()
